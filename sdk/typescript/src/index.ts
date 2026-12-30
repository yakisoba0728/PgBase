export * from "./types.js";
export * from "./auth-store.js";
export * from "./admin.js";
export { AuthRealm, OAuthCallbackError } from "./auth-protocol.js";
export { Files } from "./files.js";
export { Records } from "./records.js";
export { RealtimeService } from "./realtime.js";
export { browserAuthStorage } from "./state-storage.js";
export type { AuthState, AuthStateStorage, StorageEventSource } from "./state-storage.js";

import { AuthRealm, passwordSession, postSession } from "./auth-protocol.js";
import { assertAuthGeneration, inAuthScope } from "./auth-scope.js";
import { AuthStore } from "./auth-store.js";
import { Files, uploadBasename } from "./files.js";
import { RealtimeService } from "./realtime.js";
import { Records, batchPath } from "./records.js";
import { requestOptions, withFields, type ProjectionOptions } from "./request-options.js";
import { SessionRotation } from "./session-rotation.js";
import { RequestTransport, type ResponseWithMetadata } from "./transport.js";
import { PgBaseError } from "./types.js";
import type {
  AuthCreationOptions, BatchFilePart, BatchHTTPRequest, BatchHTTPResult, BatchMultipartRequest,
  BatchOperation, BatchOptions, BatchResult, CollectionCreateInput, CollectionTypeMap, FilterParams,
  Query, RecordData, RecordGetOptions, RecordScope, RecordsOptions, RecordWriteOptions,
  RequestOptions, UserSession,
} from "./types.js";

/** The server's maximum native page size; larger values are clamped to it. */
const iteratePageSize = 200;

/**
 * `C` maps collection names to generated record types (`pgbase schema types --lang ts`).
 * Without it every collection is untyped, exactly as before.
 */
export class PgBaseClient<C extends CollectionTypeMap = Record<never, never>> {
  readonly auth: AuthStore;
  readonly realtime: RealtimeService;
  private readonly transport: RequestTransport;
  private readonly sessions: SessionRotation;
  /** Cancel older reads with the same request URL, or requests with an explicit key. */
  autoCancellation = true;

  constructor(
    readonly baseURL: string,
    options: { fetch?: typeof fetch; auth?: AuthStore } = {},
  ) {
    this.auth = options.auth ?? new AuthStore();
    this.transport = new RequestTransport(this, options.fetch ?? globalThis.fetch.bind(globalThis));
    this.sessions = new SessionRotation(this);
    this.realtime = new RealtimeService(this);
  }

  register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
    return passwordSession(this, "register", email, password, options, signal);
  }

  /** Binds authentication calls to an explicit auth realm without changing record APIs. */
  realm(name: string): AuthRealm {
    return new AuthRealm(this, name);
  }

  login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
    return passwordSession(this, "login", email, password, options, signal);
  }

  session(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    const [query, requestSignal] = requestOptions(options, signal);
    return this._request(withFields("/api/v1/auth/session", query), {}, requestSignal, query?.requestKey);
  }

  logout(signal?: AbortSignal): Promise<void> { return this._logout("/api/v1/auth/logout", signal); }

  /** Internal session rotation/logout ordering shared by public and realm auth. */
  _refresh(path: string, signal?: AbortSignal): Promise<UserSession> {
    return this.sessions.refresh(path, signal);
  }

  _logout(path: string, signal?: AbortSignal): Promise<void> {
    return this.sessions.logout(path, signal);
  }

  /** Clears the local session once the server confirms the change or the outcome is unknown. */
  changePassword(
    currentPassword: string,
    newPassword: string,
    signal?: AbortSignal,
  ): Promise<void> {
    return this.clearAfter("/api/v1/auth/change-password", JSON.stringify({ currentPassword, newPassword }), signal);
  }

  requestPasswordReset(email: string, signal?: AbortSignal): Promise<void> {
    return this._request<void>("/api/v1/auth/request-password-reset", {
      method: "POST",
      body: JSON.stringify({ email }),
    }, signal);
  }

  requestOTP(email: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<{ otpId: string; expiresAt: string }>> {
    const [query, requestSignal] = requestOptions(options, signal);
    return this._request(withFields("/api/v1/auth/otp/request", query), { method: "POST", body: JSON.stringify({ email }) }, requestSignal, query?.requestKey);
  }

  completeOTP(otpId: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    return postSession(this, "/api/v1/auth/otp/complete", { otpId, code }, { mfa: true }, options, signal);
  }

  confirmPasswordReset(token: string, newPassword: string, signal?: AbortSignal): Promise<void> {
    return this._request<void>("/api/v1/auth/confirm-password-reset", {
      method: "POST",
      body: JSON.stringify({ token, newPassword }),
    }, signal);
  }

  requestVerification(signal?: AbortSignal): Promise<void> {
    return this._request<void>("/api/v1/auth/request-verification", { method: "POST", body: "{}" }, signal);
  }

  confirmVerification(token: string, signal?: AbortSignal): Promise<void> {
    return this._request<void>("/api/v1/auth/confirm-verification", {
      method: "POST",
      body: JSON.stringify({ token }),
    }, signal);
  }

  requestEmailChange(
    currentPassword: string,
    newEmail: string,
    signal?: AbortSignal,
  ): Promise<void> {
    return this._request<void>("/api/v1/auth/request-email-change", {
      method: "POST",
      body: JSON.stringify({ currentPassword, newEmail }),
    }, signal);
  }

  /** Clears the local session once the server confirms the change or the outcome is unknown. */
  confirmEmailChange(token: string, signal?: AbortSignal): Promise<void> {
    return this.clearAfter("/api/v1/auth/confirm-email-change", JSON.stringify({ token }), signal);
  }

  /**
   * The server revokes sessions only when the change commits. A definite
   * 4xx rejection keeps the local session; success, a 5xx or a transport
   * failure (where the change may have committed) clears it.
   */
  private async clearAfter(path: string, body: string, signal?: AbortSignal): Promise<void> {
    const generation = this.auth.generation;
    try {
      await this._request<void>(path, { method: "POST", body }, signal);
    } catch (error) {
      const rejected = error instanceof PgBaseError && error.status >= 400 && error.status < 500;
      if (!rejected && generation === this.auth.generation) this.auth.clear();
      throw error;
    }
    if (generation === this.auth.generation) this.auth.clear();
  }

  /**
   * A collection named in the client's `Collections` map uses its generated
   * record and create types. `{ scope: "public" }` uses the anonymous record
   * routes without the bearer.
   */
  records<K extends keyof C & string>(collection: K, options?: RecordsOptions): Records<C[K]["record"], CollectionCreateInput<C[K]>>;
  records<T extends RecordData = RecordData>(collection: string, options?: RecordsOptions): Records<T>;
  records(collection: string, options: RecordsOptions = {}): Records<RecordData, unknown> {
    return new Records(this, collection, options.scope);
  }

  /**
   * Constructs a pgBase filter expression without interpolating values.
   *
   * Parameters use `{:name}` placeholders.  Strings, dates (as UTC RFC 3339,
   * for example `"2026-01-02T03:04:05.000Z"`),
   * arrays, and objects are emitted as quoted filter literals; scalar boolean,
   * number, and null values retain their filter-literal form.  A placeholder
   * without a matching parameter is left unchanged so server validation can
   * report the incomplete expression.
   */
  filter(expression: string, params?: FilterParams): string {
    if (!params || Object.keys(params).length === 0) return expression;
    return expression.replace(/\{:([\w.-]+)\}/g, (placeholder, key: string) =>
      Object.prototype.hasOwnProperty.call(params, key) ? filterLiteral(params[key]) : placeholder,
    );
  }

  batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: ProjectionOptions<BatchOptions, ""> | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchResult<T>[] }>;
  batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchResult<Partial<T>>[] }>;
  batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchResult<Partial<T>>[] }> {
    return this.submitBatch<BatchResult<Partial<T>>>({ operations }, options, signal);
  }

  batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: ProjectionOptions<BatchOptions, ""> | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchHTTPResult<T>[] }>;
  batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchHTTPResult<Partial<T>>[] }>;
  batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchHTTPResult<Partial<T>>[] }> {
    return this.submitBatch<BatchHTTPResult<Partial<T>>>({ requests }, options, signal);
  }

  private submitBatch<T>(
    body: { operations: unknown[] } | { requests: unknown[] }, options?: BatchOptions | AbortSignal, signal?: AbortSignal,
  ): Promise<{ results: T[] }> {
    const [query, requestSignal] = requestOptions(options, signal);
    return this._request(withFields(batchPath(query?.scope), query), {
      method: "POST", body: JSON.stringify(body),
    }, requestSignal, query?.requestKey);
  }

  /** The `requests` part is always sent before the file parts, as anonymous batches require. */
  batchMultipart<T extends RecordData = RecordData>(requests: BatchMultipartRequest<T>[], files: Record<string,BatchFilePart>, options?: AbortSignal | { signal?: AbortSignal; scope?: RecordScope }): Promise<{ results: BatchHTTPResult<T>[] }> {
    const { signal, scope } = options && "aborted" in options ? { signal: options, scope: undefined } : options ?? {};
    const path = batchPath(scope);
    const body = new FormData();
    body.append("requests", JSON.stringify({ requests }));
    for (const [key, file] of Object.entries(files)) {
      const filename = uploadBasename(file.filename);
      if (key === "requests" || key === "" || filename === "") throw new PgBaseError(0, "invalid_batch_file");
      body.append(key, file.blob, filename);
    }
    return this._request(path, { method: "POST", body }, signal);
  }

  files(collection: string, recordID: string): Files {
    return new Files(this, collection, recordID);
  }

  completeMFA(challengeToken: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    return postSession(this, "/api/v1/auth/mfa/complete", { challengeToken, code }, {}, options, signal);
  }

  beginTOTPEnrollment(currentPassword: string, signal?: AbortSignal): Promise<{ secret: string; otpAuthUrl: string }> {
    return this._request("/api/v1/auth/totp/enroll", { method: "POST", body: JSON.stringify({ currentPassword }) }, signal);
  }

  confirmTOTPEnrollment(code: string, signal?: AbortSignal): Promise<{ codes: string[] }> {
    return this._request("/api/v1/auth/totp/confirm", { method: "POST", body: JSON.stringify({ code }) }, signal);
  }

  disableTOTP(currentPassword: string, code: string, signal?: AbortSignal): Promise<void> {
    return this._request("/api/v1/auth/totp/disable", {
      method: "POST",
      body: JSON.stringify({ currentPassword, code }),
    }, signal);
  }

  /**
   * Reads every matching record, one cursor page at a time. Pages default to
   * the server's 200-row maximum; `query.limit` overrides it. The server still
   * shortens a page that would exceed its response budget.
   */
  iterate<T extends RecordData>(collection: string, query?: ProjectionOptions<Query, "">, signal?: AbortSignal): AsyncGenerator<T>;
  iterate<T extends RecordData>(collection: string, query?: Query, signal?: AbortSignal): AsyncGenerator<Partial<T>>;
  async *iterate<T extends RecordData>(
    collection: string,
    query: Query = {},
    signal?: AbortSignal,
  ): AsyncGenerator<Partial<T>> {
    // Buffered rows and the next cursor belong to the session that began reading.
    const generation = this.auth.generation;
    let cursor = query.cursor;
    do {
      assertAuthGeneration(this.auth, generation);
      const page = await this.records<T>(collection).list({ ...query, cursor, limit: query.limit ?? iteratePageSize, total: undefined }, signal);
      for (const record of page.items) {
        assertAuthGeneration(this.auth, generation);
        yield record;
      }
      cursor = page.nextCursor;
    } while (cursor);
  }

  _request<T>(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<T> {
    return inAuthScope(this.auth, async () => (await this._response<T>(path, init, signal, requestKey)).body);
  }

  /** Cancels an in-flight request started with this key. */
  cancelRequest(requestKey: string): void { this.transport.cancelRequest(requestKey); }
  /** Cancels every keyed in-flight request. */
  cancelAllRequests(): void { this.transport.cancelAllRequests(); }

  /** Low-level request; null disables cancellation and a string supplies an explicit key. */
  send<T>(path: string, init: RequestInit = {}, options: RequestOptions = {}): Promise<T> {
    return this._request<T>(path, init, options.signal, options.requestKey);
  }

  _response<T>(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<T>> {
    return this.transport.json<T>(path, init, signal, requestKey);
  }

  _responseText(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<string>> {
    return this.transport.text(path, init, signal, requestKey);
  }

  /** Reads a binary body (file downloads) under the same auth and error handling as JSON. */
  _blob(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<Blob> {
    return inAuthScope(this.auth, async () => (await this.transport.blob(path, init, signal, requestKey)).body);
  }

  _eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response> {
    return this.transport.eventStream(path, lastEventId, signal);
  }
}

function filterLiteral(value: unknown): string {
  switch (typeof value) {
    case "boolean":
    case "number":
      // Preserve non-finite numeric tokens for server validation.
      return String(value);
    case "string":
      return JSON.stringify(value);
    case "undefined":
      return "null";
    default:
      if (value === null) return "null";
      // RFC 3339 with the "T" separator: the server's timestamp filter
      // literals require it and reject the space-separated form.
      if (value instanceof Date) return JSON.stringify(value.toISOString());
      const serialized = JSON.stringify(value);
      // Aggregate JSON is encoded as one quoted filter
      // string rather than treating it as filter syntax.
      if (serialized?.startsWith("[") || serialized?.startsWith("{")) return JSON.stringify(serialized);
      // JSON.stringify(function () {}) and JSON.stringify(Symbol()) are
      // undefined. Returning that value lets String.replace retain the
      // upstream SDK's observable `undefined` replacement behavior.
      return serialized as unknown as string;
  }
}
