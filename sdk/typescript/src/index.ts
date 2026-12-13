export * from "./types.js";
export * from "./auth-store.js";
export { RealtimeService } from "./realtime.js";
import { AuthStore } from "./auth-store.js";
import { RealtimeService } from "./realtime.js";
import { PgBaseError, MFAChallengeError } from "./types.js";
import type { AuthCreationOptions, OAuthStartOptions, OAuthCompleteOptions, RecordScope, RecordsOptions } from "./types.js";
import type { User, UserSession, GeoPoint, RecordData, CollectionTypeMap, CollectionCreateInput, FilterParams, RecordPage, PocketBaseListOptions, PocketBasePage, RecordUpdateInput, RecordMutation, RecordResult, RecordMutationResult, RecordJSONResult, Query, RecordGetOptions, RecordWriteOptions, BatchOptions, RecordEvent, EventOptions, RealtimeSubscriptionOptions, RealtimeEvent, RealtimeCustomEvent, RealtimeSubscriptionEvent, RequestOptions, OAuthLaunchOptions, OAuthBrowserAdapter, BatchOperation, BatchUpsertOperation, BatchResult, BatchHTTPRequest, BatchMultipartRequest, BatchHTTPResult, BatchFilePart, FileInfo, MFAChallenge, AuthMethods, OAuthStart } from "./types.js";
import { parseEventStream, canonicalDeliveryCursor, deliveryCursor, recordEvent, waitForReconnect, healthyStreamMs } from "./sse.js";

export * from "./admin.js";
import { responseJSON } from "./response.js";
export { browserAuthStorage } from "./state-storage.js";
export type { AuthState, AuthStateStorage, StorageEventSource } from "./state-storage.js";

type ResponseWithMetadata<T> = { body: T; etag?: string; enrichmentFailed?: true };

/**
 * `C` maps collection names to generated record types (`pgbase schema types --lang ts`).
 * Without it every collection is untyped, exactly as before.
 */
export class PgBaseClient<C extends CollectionTypeMap = Record<never, never>> {
  readonly auth: AuthStore;
  readonly realtime: RealtimeService;
  private readonly fetcher: typeof fetch;
  private pendingRefresh?: Promise<UserSession>;
  private pendingLogout?: Promise<void>;
  private refreshGeneration?: number;
  private refreshOrigin?: number;
  private readonly requestControllers = new Map<string, AbortController>();
  /** Cancel older reads with the same request URL, or requests with an explicit key. */
  autoCancellation = true;

  constructor(
    readonly baseURL: string,
    options: { fetch?: typeof fetch; auth?: AuthStore } = {},
  ) {
    this.fetcher = options.fetch ?? globalThis.fetch.bind(globalThis);
    this.auth = options.auth ?? new AuthStore();
    this.realtime = new RealtimeService(this);
  }

  register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
    return this.authenticate("/api/v1/auth/register", email, password, options, signal);
  }

  /** Binds authentication calls to an explicit auth realm without changing record APIs. */
  realm(name: string): AuthRealm {
    return new AuthRealm(this, name);
  }

  login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
    return this.authenticate("/api/v1/auth/login", email, password, options, signal).catch((error) => { throw mfaChallenge(error); });
  }

  session(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    const [query, requestSignal] = recordGetArguments(options, signal);
    return this.request(authFieldsPath("/api/v1/auth/session", query), {}, requestSignal, query?.requestKey);
  }

  logout(signal?: AbortSignal): Promise<void> { return this._logout("/api/v1/auth/logout", signal); }

  /** Internal session rotation/logout ordering shared by public and realm auth. */
  _refresh(path: string, signal?: AbortSignal): Promise<UserSession> {
    const queuedGeneration = this.auth.generation;
    const queuedOrigin = this.refreshGeneration === queuedGeneration ? this.refreshOrigin : queuedGeneration;
    const previous = this.pendingRefresh;
    const logout = this.pendingLogout;
    const operation = (async () => {
      if (logout) await logout.catch(() => {});
      if (previous) await previous.catch(() => {});
      // Earlier queued rotations may replace our token, but an explicit login
      // or logout must not let old work act on another session.
      if (queuedGeneration !== this.auth.generation && (this.refreshGeneration !== this.auth.generation || this.refreshOrigin !== queuedOrigin)) {
        throw new PgBaseError(403, "session_changed");
      }
      if (!this.auth.token) throw new PgBaseError(0, "authentication_required");
      const generation = this.auth.generation;
      const session = refreshSession(await this._request<unknown>(path, { method: "POST" }, signal));
      assertAuthGeneration(this.auth, generation);
      if (this.refreshGeneration !== generation) this.refreshOrigin = generation;
      this.refreshGeneration = generation + 1;
      return acceptAuthSession(this.auth, generation, session, true);
    })();
    this.pendingRefresh = operation;
    const clear = () => { if (this.pendingRefresh === operation) this.pendingRefresh = undefined; };
    void operation.then(clear, clear);
    return operation;
  }

  _logout(path: string, signal?: AbortSignal): Promise<void> {
    const generation = this.auth.generation;
    const refresh = this.pendingRefresh;
    const origin = this.refreshGeneration === generation ? this.refreshOrigin : generation;
    const operation = (async () => {
      if (refresh) await refresh.catch(() => {});
      if (generation !== this.auth.generation && (this.refreshGeneration !== this.auth.generation || this.refreshOrigin !== origin)) return;
      const current = this.auth.generation;
      try { await this._request<void>(path, { method: "POST" }, signal); }
      finally { if (current === this.auth.generation) this.auth.clear(); }
    })();
    this.pendingLogout = operation;
    const clear = () => { if (this.pendingLogout === operation) this.pendingLogout = undefined; };
    void operation.then(clear, clear);
    return operation;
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
    return this.request<void>("/api/v1/auth/request-password-reset", {
      method: "POST",
      body: JSON.stringify({ email }),
    }, signal);
  }

  requestOTP(email: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<{ otpId: string; expiresAt: string }>> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    return this.request(authFieldsPath("/api/v1/auth/otp/request", query), { method: "POST", body: JSON.stringify({ email }) }, requestSignal, query?.requestKey);
  }

  async completeOTP(otpId: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    const generation = this.auth.generation;
    try { const session = await this.request<UserSession>(authFieldsPath("/api/v1/auth/otp/complete", query), { method: "POST", body: JSON.stringify({ otpId, code }) }, requestSignal, query?.requestKey); return acceptAuthSession(this.auth, generation, session, !!(session.token && session.user)); }
    catch (error) { throw mfaChallenge(error); }
  }

  confirmPasswordReset(token: string, newPassword: string, signal?: AbortSignal): Promise<void> {
    return this.request<void>("/api/v1/auth/confirm-password-reset", {
      method: "POST",
      body: JSON.stringify({ token, newPassword }),
    }, signal);
  }

  requestVerification(signal?: AbortSignal): Promise<void> {
    return this.request<void>("/api/v1/auth/request-verification", { method: "POST", body: "{}" }, signal);
  }

  confirmVerification(token: string, signal?: AbortSignal): Promise<void> {
    return this.request<void>("/api/v1/auth/confirm-verification", {
      method: "POST",
      body: JSON.stringify({ token }),
    }, signal);
  }

  requestEmailChange(
    currentPassword: string,
    newEmail: string,
    signal?: AbortSignal,
  ): Promise<void> {
    return this.request<void>("/api/v1/auth/request-email-change", {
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
      await this.request<void>(path, { method: "POST", body }, signal);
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

  batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchResult<T>[] }> {
    const [query, requestSignal] = recordGetArguments(options as BatchOptions | AbortSignal | undefined, signal);
    return this.request(`${batchPath(query?.scope)}${query?.fields === undefined ? "" : `?fields=${encodeURIComponent(query.fields)}`}`, { method: "POST", body: JSON.stringify({ operations }) }, requestSignal, query?.requestKey);
  }

  batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{ results: BatchHTTPResult<T>[] }> {
    const [query, requestSignal] = recordGetArguments(options as BatchOptions | AbortSignal | undefined, signal);
    return this.request(`${batchPath(query?.scope)}${query?.fields === undefined ? "" : `?fields=${encodeURIComponent(query.fields)}`}`, { method: "POST", body: JSON.stringify({ requests }) }, requestSignal, query?.requestKey);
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
    return this.request(path, { method: "POST", body }, signal);
  }

  files(collection: string, recordID: string): Files {
    return new Files(this, collection, recordID);
  }

  async completeMFA(challengeToken: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    const generation = this.auth.generation;
    const session = await this.request<UserSession>(authFieldsPath("/api/v1/auth/mfa/complete", query), { method: "POST", body: JSON.stringify({ challengeToken, code }) }, requestSignal, query?.requestKey);
    return acceptAuthSession(this.auth, generation, session, !!(session.token && session.user));
  }

  beginTOTPEnrollment(currentPassword: string, signal?: AbortSignal): Promise<{ secret: string; otpAuthUrl: string }> {
    return this.request("/api/v1/auth/totp/enroll", { method: "POST", body: JSON.stringify({ currentPassword }) }, signal);
  }

  confirmTOTPEnrollment(code: string, signal?: AbortSignal): Promise<{ codes: string[] }> {
    return this.request("/api/v1/auth/totp/confirm", { method: "POST", body: JSON.stringify({ code }) }, signal);
  }

  disableTOTP(currentPassword: string, code: string, signal?: AbortSignal): Promise<void> {
    return this.request("/api/v1/auth/totp/disable", {
      method: "POST",
      body: JSON.stringify({ currentPassword, code }),
    }, signal);
  }

  /**
   * Reads every matching record, one cursor page at a time. Pages default to
   * the server's 200-row maximum; `query.limit` overrides it. The server still
   * shortens a page that would exceed its response budget.
   */
  async *iterate<T extends RecordData>(
    collection: string,
    query: Query = {},
    signal?: AbortSignal,
  ): AsyncGenerator<T> {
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

  _request<T>(path: string, init?: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<T> {
    return this.request(path, init, signal, requestKey);
  }

  /** Cancels an in-flight request started with this key. */
  cancelRequest(requestKey: string): void { this.requestControllers.get(requestKey)?.abort(); }
  /** Cancels every keyed in-flight request. */
  cancelAllRequests(): void { for (const controller of this.requestControllers.values()) controller.abort(); this.requestControllers.clear(); }

  /** Low-level request; null disables cancellation and a string supplies an explicit key. */
  send<T>(path: string, init: RequestInit = {}, options: RequestOptions = {}): Promise<T> {
    return inAuthScope(this.auth, async () => (await this.readResponse(path, init, options.signal, options.requestKey,
      (response) => responseJSON(response, () => { throw new PgBaseError(response.status, "invalid_response_body"); }))).body as T);
  }

  async _response<T>(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<T>> {
    return this.readResponse(path, init, signal, requestKey,
      async (response) => await responseJSON(response, () => { throw new PgBaseError(response.status, "invalid_response_body"); }) as T);
  }

  async _responseText(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<string>> {
    return this.readResponse(path, init, signal, requestKey, (response) => response.text());
  }

  /** Reads a binary body (file downloads) under the same auth and error handling as JSON. */
  _blob(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<Blob> {
    return inAuthScope(this.auth, async () => (await this.readResponse(path, init, signal, requestKey, (response) => response.blob(), "*/*")).body);
  }

  private async readResponse<T>(path: string, init: RequestInit, signal: AbortSignal | undefined, requestKey: string | null | undefined, read: (response: Response) => Promise<T>, accept = "application/json"): Promise<ResponseWithMetadata<T>> {
    const generation = this.auth.generation;
    const method = (init.method ?? "GET").toUpperCase();
    const key = requestKey === undefined && (method === "GET" || method === "HEAD") ? `${method} ${path}` : requestKey;
    // RequestInit.signal is part of send's public fetch-compatible contract.
    // Both sources stay active when the caller also supplies RequestOptions.
    const keyed = this.keyedSignal(key, signal, init.signal);
    try {
      assertAuthGeneration(this.auth, generation);
      const response = await this.fetchResponse(path, init, keyed.signal, accept);
      assertAuthGeneration(this.auth, generation);
      const body = await read(response);
      assertAuthGeneration(this.auth, generation);
      const result: ResponseWithMetadata<T> = { body, etag: response.headers.get("ETag") ?? undefined };
      if (response.headers.get("PgBase-Enrichment") === "failed") result.enrichmentFailed = true;
      return result;
    } catch (error) {
      assertAuthGeneration(this.auth, generation);
      throw error;
    } finally { keyed.cleanup(); }
  }

  async _eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response> {
    const headers = new Headers({ Accept: "text/event-stream" });
    if (this.auth.token) {
      headers.set("Authorization", `Bearer ${this.auth.token}`);
    }
    if (lastEventId !== undefined) {
      headers.set("Last-Event-ID", String(lastEventId));
    }
    const response = await this.fetcher(new URL(path, this.baseURL), { headers, signal });
    if (!response.ok) {
      throw await responseError(response);
    }
    if (!response.body) {
      throw new PgBaseError(0, "event_stream_unavailable");
    }
    return response;
  }

  private async authenticate(
	path: string,
	email: string,
	password: string,
	options?: AuthCreationOptions | AbortSignal,
	signal?: AbortSignal,
	): Promise<UserSession> {
	const [query, requestSignal] = recordGetArguments(options, signal);
	const generation = this.auth.generation;
	const session = await this.request<UserSession>(`${path}${query?.fields === undefined ? "" : `?fields=${encodeURIComponent(query.fields)}`}`, {
		method: "POST",
		body: JSON.stringify({ email, password, ...(path.endsWith("/register") && query?.profile !== undefined ? { fields: query.profile } : {}) }),
	}, requestSignal, query?.requestKey);
    return acceptAuthSession(this.auth, generation, session, !!session.token);
  }

  private request<T>(path: string, init: RequestInit = {}, signal?: AbortSignal, requestKey?: string | null): Promise<T> {
    return inAuthScope(this.auth, async () => (await this._response<T>(path, init, signal, requestKey)).body);
  }

  private async fetchResponse(path: string, init: RequestInit = {}, signal?: AbortSignal, accept = "application/json"): Promise<Response> {
    const base = new URL(this.baseURL);
    const url = new URL(path, base);
    if (url.origin !== base.origin) throw new PgBaseError(0, "invalid_path");
    const headers = new Headers(init.headers);
    headers.set("Accept", accept);
    // Anonymous routes refuse any Authorization header.
    if (this.auth.token && !url.pathname.startsWith("/api/v1/public/")) {
      headers.set("Authorization", `Bearer ${this.auth.token}`);
    }
    // Let fetch infer the media type and multipart boundary for non-string bodies.
    if (typeof init.body === "string" && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json");
    }

    const response = await this.fetcher(url, { ...init, headers, signal });
    if (!response.ok) {
      throw await responseError(response);
    }
	return response;
  }

  private keyedSignal(key?: string | null, ...signals: (AbortSignal | null | undefined)[]): { signal: AbortSignal | undefined; cleanup: () => void } {
    const sources = [...new Set(signals.filter((signal): signal is AbortSignal => !!signal))];
    const requestKey = key && this.autoCancellation ? key : undefined;
    if (!requestKey && sources.length < 2) return { signal: sources[0], cleanup: () => {} };
    if (requestKey) this.cancelRequest(requestKey);
    const controller = new AbortController();
    if (requestKey) this.requestControllers.set(requestKey, controller);
    const removeListeners: (() => void)[] = [];
    for (const signal of sources) {
      const abort = () => controller.abort(signal.reason);
      if (signal.aborted) { abort(); break; }
      signal.addEventListener("abort", abort, { once: true });
      removeListeners.push(() => signal.removeEventListener("abort", abort));
    }
    return { signal: controller.signal, cleanup: () => {
      for (const remove of removeListeners) remove();
      if (requestKey && this.requestControllers.get(requestKey) === controller) this.requestControllers.delete(requestKey);
    } };
  }
}

/** Maps a non-2xx response's error envelope, keeping the server request ID. */
async function responseError(response: Response): Promise<PgBaseError> {
  const body = await responseJSON(response, () => undefined) as Record<string, unknown> | undefined;
  const error = body?.error as { code?: string; details?: Record<string, string[]>; requestId?: unknown } | undefined;
  const requestId = typeof error?.requestId === "string" && error.requestId ? error.requestId : response.headers.get("X-Request-ID") ?? undefined;
  return new PgBaseError(response.status, error?.code ?? "request_failed", error?.details ?? {}, response.headers.get("ETag") ?? undefined, response.headers.get("Retry-After") ?? undefined, requestId);
}

/** Turns an `mfa_required` failure into a typed challenge, keeping its response metadata. */
function mfaChallenge(error: unknown): unknown {
  if (!(error instanceof PgBaseError) || error.code !== "mfa_required" || error instanceof MFAChallengeError) return error;
  const [challengeToken] = error.details.challengeToken ?? [];
  const [expiresAt] = error.details.expiresAt ?? [];
  if (!challengeToken || !expiresAt) return error;
  return new MFAChallengeError(error.status, error.code, error.details, { challengeToken, expiresAt }, error);
}

function recordScope(scope: RecordScope | undefined): RecordScope {
  if (scope === undefined || scope === "user" || scope === "public") return scope ?? "user";
  throw new PgBaseError(0, "invalid_record_scope");
}

function batchPath(scope: RecordScope | undefined): string {
  return `/api/v1/${recordScope(scope)}/collections/batch`;
}

/** The server's maximum native page size; larger values are clamped to it. */
const iteratePageSize = 200;

function assertAuthGeneration(auth: AuthStore, generation: number): void {
  if (generation !== auth.generation) throw new PgBaseError(403, "session_changed");
}

/** Check the final auth continuation and account for exactly our own save. */
function acceptAuthSession<T extends Partial<UserSession>>(auth: AuthStore, generation: number, session: T, adopt: boolean): T {
  assertAuthGeneration(auth, generation);
  if (adopt) {
    const expected = generation + 1;
    try { auth.save(session.token!, session.user); }
    catch (error) { assertAuthGeneration(auth, expected); throw error; }
    // Storage/listeners are caller-owned and may synchronously change auth.
    assertAuthGeneration(auth, expected);
  }
  return session;
}

/** Includes a wrapper's asynchronous mapping, not only its HTTP body read. */
async function inAuthScope<T>(auth: AuthStore, action: () => Promise<T>): Promise<T> {
  const generation = auth.generation;
  try {
    const result = await action();
    assertAuthGeneration(auth, generation);
    return result;
  } catch (error) {
    assertAuthGeneration(auth, generation);
    throw error;
  }
}

export class AuthRealm {
  constructor(private readonly client: PgBaseClient, readonly name: string) {}
  private path(action: string): string { return `/api/v1/auth/${encodeURIComponent(this.name)}/${action}`; }
  private async authenticate(action: "register" | "login", email: string, password: string, options?: AuthCreationOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
	const [query, requestSignal] = recordGetArguments(options, signal);
    const generation = this.client.auth.generation;
    try {
      const session = await this.client._request<UserSession>(`${this.path(action)}${query?.fields === undefined ? "" : `?fields=${encodeURIComponent(query.fields)}`}`, { method: "POST", body: JSON.stringify({ email, password, ...(action === "register" && query?.profile !== undefined ? { fields: query.profile } : {}) }) }, requestSignal, query?.requestKey);
      return acceptAuthSession(this.client.auth, generation, session, !!session.token);
    } catch (error) {
      throw mfaChallenge(error);
    }
  }
  register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession> { return this.authenticate("register", email, password, options, signal); }
  login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession> { return this.authenticate("login", email, password, options, signal); }
  /** Returns the sign-in methods enabled for this auth collection. */
  methods(signal?: AbortSignal): Promise<AuthMethods> {
    return inAuthScope(this.client.auth, async () => {
      const methods = await this.client._request<Omit<AuthMethods, "oauth2"> & { oauth2?: AuthMethods["oauth2"] }>(this.path("methods"), {}, signal);
      return { ...methods, oauth2: methods.oauth2 ?? { enabled: false, providers: [] } };
    });
  }
  /** Rotates the current bearer token after validating its replacement session. */
  refresh(signal?: AbortSignal): Promise<UserSession> { return this.client._refresh(this.path("refresh"), signal); }
  session(signal?: AbortSignal): Promise<UserSession> { return this.client._request(this.path("session"), {}, signal); }
  logout(signal?: AbortSignal): Promise<void> { return this.client._logout(this.path("logout"), signal); }
  requestPasswordReset(email: string, signal?: AbortSignal): Promise<void> { return this.client._request(this.path("request-password-reset"), { method: "POST", body: JSON.stringify({ email }) }, signal); }
  requestOTP(email: string, signal?: AbortSignal): Promise<{ otpId: string; expiresAt: string }> { return this.client._request(this.path("otp/request"), { method: "POST", body: JSON.stringify({ email }) }, signal); }
  async completeOTP(otpId: string, code: string, signal?: AbortSignal): Promise<UserSession> {
    const generation = this.client.auth.generation;
    try { const session = await this.client._request<UserSession>(this.path("otp/complete"), { method: "POST", body: JSON.stringify({ otpId, code }) }, signal); return acceptAuthSession(this.client.auth, generation, session, !!session.token); }
    catch (error) { throw mfaChallenge(error); }
  }
  profile<T extends RecordData = RecordData>(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    const [query, requestSignal] = recordGetArguments(options, signal);
    const parameters = new URLSearchParams();
    if (query?.expand !== undefined) parameters.set("expand", query.expand);
    if (query?.fields !== undefined) parameters.set("fields", query.fields);
    return inAuthScope(this.client.auth, async () => (await this.client._request<{ attributes: T }>(`${this.path("profile")}${parameters.size ? `?${parameters}` : ""}`, {}, requestSignal, query?.requestKey)).attributes);
  }
  updateProfile<T extends RecordData = RecordData>(profile: T, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    const suffix = query?.fields === undefined ? "" : `?fields=${encodeURIComponent(query.fields)}`;
    return inAuthScope(this.client.auth, async () => (await this.client._request<{ attributes: T }>(`${this.path("profile")}${suffix}`, { method: "PATCH", body: JSON.stringify(profile) }, requestSignal, query?.requestKey)).attributes);
  }
  oauthStart(provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart> { const [start, requestSignal] = oauthStartArguments(options, signal); return this.client._request(this.path("oauth/start"), { method: "POST", body: JSON.stringify({ provider, redirectUri, ...start }) }, requestSignal); }
  /** Starts OAuth and delegates browser/popup/deep-link navigation to the host. */
  async oauthStartAndOpen(provider: string, redirectUri: string, options: OAuthLaunchOptions & OAuthStartOptions, signal?: AbortSignal): Promise<OAuthStart> {
    const started = await this.oauthStart(provider, redirectUri, { requireCodeVerifier: options.requireCodeVerifier }, signal);
    await options.open(started.authorizationUrl);
    return started;
  }
  async oauthWithBrowser<T extends RecordData = RecordData>(provider: string, redirectUri: string, adapter: OAuthBrowserAdapter, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession> {
    const [query, requestSignal] = recordGetArguments(options, signal);
    try {
      // The verifier never leaves this call, so a leaked callback URL cannot complete the flow.
      const started = await this.oauthStart(provider, redirectUri, { requireCodeVerifier: true }, requestSignal);
      const expectedState = new URL(started.authorizationUrl).searchParams.get("state");
      if (!expectedState) throw new OAuthCallbackError("invalid_start", "The OAuth start URL is missing state.");
      await adapter.open(started.authorizationUrl);
      const callback = await callbackWithAbort(adapter, requestSignal);
      if (callback.origin !== new URL(redirectUri).origin) throw new OAuthCallbackError("invalid_callback_origin", "The OAuth callback origin does not match the redirect URL.");
      const providerError = callback.searchParams.get("error");
      if (providerError) throw new OAuthCallbackError(providerError, callback.searchParams.get("error_description") ?? undefined);
      const state = callback.searchParams.get("state"); const code = callback.searchParams.get("code");
      if (!state || !code) throw new OAuthCallbackError("invalid_callback", "The OAuth callback is missing state or code.");
      if (state !== expectedState) throw new OAuthCallbackError("invalid_state", "The OAuth callback state does not match the OAuth start state.");
      return await this.oauthComplete(provider, state, code, { ...query, codeVerifier: started.codeVerifier }, requestSignal) as UserSession;
    } finally { adapter.close?.(); }
  }
  oauthLink(currentPassword: string, provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart> { const [start, requestSignal] = oauthStartArguments(options, signal); return this.client._request("/api/v1/auth/oauth/link", { method: "POST", body: JSON.stringify({ currentPassword, provider, redirectUri, ...start }) }, requestSignal); }
  /** Removes the signed-in user's link to an OAuth provider. */
  oauthUnlink(provider: string, signal?: AbortSignal): Promise<void> { return this.client._request(`/api/v1/auth/oauth/providers/${encodeURIComponent(provider)}`, { method: "DELETE" }, signal); }
  /** The signed-in user's stored OAuth avatar; show it with `URL.createObjectURL`. */
  avatar(signal?: AbortSignal): Promise<Blob> { return this.client._blob("/api/v1/auth/avatar", {}, signal); }
  async oauthComplete<T extends RecordData = RecordData>(provider: string, state: string, code: string, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> { const [query, requestSignal] = recordGetArguments(options, signal); const generation = this.client.auth.generation; const session = await this.client._request<UserSession>(authFieldsPath("/api/v1/auth/oauth/complete", query), { method: "POST", body: JSON.stringify({ provider, state, code, ...(query?.codeVerifier === undefined ? {} : { codeVerifier: query.codeVerifier }), ...(query?.profile === undefined ? {} : { fields: query.profile }) }) }, requestSignal, query?.requestKey); return acceptAuthSession(this.client.auth, generation, session, !!(session.token && session.user)); }
  oauthCompleteFromURL<T extends RecordData = RecordData>(provider: string, callbackURL: string | URL, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>> {
    const url = typeof callbackURL === "string" ? new URL(callbackURL) : callbackURL;
    const providerError = url.searchParams.get("error");
    if (providerError) throw new OAuthCallbackError(providerError, url.searchParams.get("error_description") ?? undefined);
    const state = url.searchParams.get("state"); const code = url.searchParams.get("code");
    if (!state || !code) throw new OAuthCallbackError("invalid_callback", "The OAuth callback is missing state or code.");
    return this.oauthComplete(provider, state, code, options, signal);
  }
}

/** Refresh responses always contain a replacement token, unlike session reads. */
function refreshSession(value: unknown): UserSession & { token: string } {
  if (!value || typeof value !== "object") throw new PgBaseError(0, "invalid_session_response");
  const session = value as Record<string, unknown>;
  const user = session.user;
  if (typeof session.token !== "string" || session.token.length === 0 || typeof session.expiresAt !== "string" || !user || typeof user !== "object") {
    throw new PgBaseError(0, "invalid_session_response");
  }
  const details = user as Record<string, unknown>;
  if (typeof details.id !== "string" || typeof details.email !== "string" || typeof details.createdAt !== "string") {
    throw new PgBaseError(0, "invalid_session_response");
  }
  if (details.verified !== undefined && typeof details.verified !== "boolean") throw new PgBaseError(0, "invalid_session_response");
  if (details.authCollection !== undefined && typeof details.authCollection !== "string") throw new PgBaseError(0, "invalid_session_response");
  if (details.authCollectionId !== undefined && typeof details.authCollectionId !== "string") throw new PgBaseError(0, "invalid_session_response");
  return { token: session.token, expiresAt: session.expiresAt, user: details as User };
}

async function callbackWithAbort(adapter: OAuthBrowserAdapter, signal?: AbortSignal): Promise<URL> {
  if (signal?.aborted) throw new DOMException("aborted", "AbortError");
  const callback = adapter.waitForCallback(signal).then((value) => typeof value === "string" ? new URL(value) : value);
  if (!signal) return callback;
  let abort!: () => void;
  try {
    return await Promise.race([callback, new Promise<never>((_, reject) => {
      abort = () => reject(new DOMException("aborted", "AbortError"));
      signal.addEventListener("abort", abort, { once: true });
      if (signal.aborted) abort();
    })]);
  } finally { signal.removeEventListener("abort", abort); }
}

export class OAuthCallbackError extends Error {
  constructor(readonly code: string, message?: string) { super(message ?? code); this.name = "OAuthCallbackError"; }
}

/** `I` is the create input; it defaults to the untyped mutation of `T`. */
export class Records<T extends RecordData, I = RecordMutation<T>> {
  readonly scope: RecordScope;
  constructor(
    private readonly client: PgBaseClient,
    private readonly collection: string,
    scope?: RecordScope,
  ) {
    this.scope = recordScope(scope);
  }

  list(query: Query = {}, signal?: AbortSignal): Promise<RecordPage<T>> {
    return this.client._request(this.listPath(query), {}, signal, query.requestKey);
  }

  /** Returns the complete { items, nextCursor? } JSON envelope without parsing numbers. */
  listJSON(query: Query = {}, signal?: AbortSignal): Promise<string> {
    return inAuthScope(this.client.auth, async () => (await this.client._responseText(this.listPath(query), {}, signal, query.requestKey)).body);
  }

  /**
   * Lists a numbered PocketBase-compatible page. This is intentionally
   * separate from [list], whose cursor contract remains native PgBase.
   */
  getList(page = 1, perPage = 30, options: PocketBaseListOptions = {}, signal?: AbortSignal): Promise<PocketBasePage<T>> {
    const parameters = new URLSearchParams({ compat: "pocketbase", page: String(page), perPage: String(perPage) });
    for (const [key, value] of Object.entries(options)) if (key !== "requestKey" && value !== undefined) parameters.set(key, String(value));
    return this.client._request(`${this.path()}?${parameters}`, {}, signal, options.requestKey);
  }

  get(id: string, signal?: AbortSignal): Promise<T>;
  get(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<T>;
  get(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    const [options, requestSignal] = recordGetArguments(optionsOrSignal, signal);
    return inAuthScope(this.client.auth, async () => (await this.getWithETag(id, options, requestSignal)).record);
  }

  getWithETag(id: string, signal?: AbortSignal): Promise<RecordResult<T>>;
  getWithETag(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordResult<T>>;
  getWithETag(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<RecordResult<T>> {
    const [options, requestSignal] = recordGetArguments(optionsOrSignal, signal);
    return this.recordResponse(this.path(id, options), {}, requestSignal, options?.requestKey);
  }

  /** Returns the complete record JSON and ETag without parsing numbers. */
  getJSON(id: string, signal?: AbortSignal): Promise<RecordJSONResult>;
  getJSON(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordJSONResult>;
  getJSON(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    const [options, requestSignal] = recordGetArguments(optionsOrSignal, signal);
    return this.recordJSONResponse(this.path(id, options), {}, requestSignal, options?.requestKey);
  }

  /** Returns the response body. Use createWithETag to detect an ID-only committed write. */
  create(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    return inAuthScope(this.client.auth, async () => (await this.createWithETag(data, idempotencyKey, options, signal)).record as T);
  }

  createWithETag(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    return this.mutationResponse(this.path(undefined, query), {
      method: "POST",
      headers: { "Idempotency-Key": idempotencyKey },
      body: JSON.stringify(data),
    }, requestSignal, query?.requestKey);
  }

  /** Sends a JSON object verbatim; retry an uncertain create with the same body and key. */
  createJSON(recordJSON: string, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    const [query, requestSignal] = recordGetArguments(options, signal);
    return this.recordJSONResponse(this.path(undefined, query), {
      method: "POST",
      headers: { "Idempotency-Key": idempotencyKey },
      body: recordJSON,
    }, requestSignal, query?.requestKey);
  }

  /** Returns the response body. Use updateWithETag to detect an ID-only committed write. */
  update(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    return inAuthScope(this.client.auth, async () => (await this.updateWithETag(id, data, etag, options, signal)).record as T);
  }

  updateWithETag(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>> {
    const [query, requestSignal] = recordGetArguments(options as RecordGetOptions | AbortSignal | undefined, signal);
    return this.mutationResponse(this.path(id, query), {
      method: "PATCH",
      headers: { "If-Match": etag },
      body: JSON.stringify(data),
    }, requestSignal, query?.requestKey);
  }

  /** Sends a record update JSON object verbatim with the current record ETag. */
  updateJSON(id: string, recordJSON: string, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    const [query, requestSignal] = recordGetArguments(options, signal);
    return this.recordJSONResponse(this.path(id, query), {
      method: "PATCH",
      headers: { "If-Match": etag },
      body: recordJSON,
    }, requestSignal, query?.requestKey);
  }

  remove(id: string, etag: string, signal?: AbortSignal): Promise<void> {
    return this.client._request(this.path(id), {
      method: "DELETE",
      headers: { "If-Match": etag },
    }, signal);
  }

  async *events(options: EventOptions = {}): AsyncGenerator<RecordEvent> {
    if (this.scope !== "user") throw new PgBaseError(0, "unsupported_record_scope", { scope: ["Record event streams are user-only; use realtime.subscribe as a guest."] });
    if (options.fields) throw new PgBaseError(0, "unsupported_event_projection", { fields: ["Metadata events do not contain records; use realtime.subscribe for projected record payloads."] });
    if (options.maxReconnects !== undefined && (!Number.isInteger(options.maxReconnects) || options.maxReconnects < 0)) throw new PgBaseError(0, "invalid_reconnect_options");
    if (options.reconnectDelayMs !== undefined && (!Number.isFinite(options.reconnectDelayMs) || options.reconnectDelayMs < 0)) throw new PgBaseError(0, "invalid_reconnect_options");
    let lastEventId = options.lastEventId === undefined ? undefined : canonicalDeliveryCursor(options.lastEventId);
    const generation = this.client.auth.generation;
    const controller = new AbortController();
    const stopOnAuthChange = this.client.auth._onChange((nextGeneration) => {
      if (nextGeneration !== generation) {
        controller.abort();
      }
    });
    const abort = () => controller.abort();
    if (options.signal?.aborted) abort();
    else options.signal?.addEventListener("abort", abort, { once: true });
    const maximumReconnects = options.maxReconnects ?? 5;
    const initialDelay = options.reconnectDelayMs ?? 250;
    let reconnects = 0;
    const deliveredEventIDs = new Set<string>();

    try {
      while (!controller.signal.aborted && generation === this.client.auth.generation) {
        let establishedAt: number | undefined;
        try {
          const response = await this.client._eventStream(this.eventsPath(), lastEventId, controller.signal);
          establishedAt = Date.now();
          for await (const message of parseEventStream(response.body!, controller.signal)) {
            if (generation !== this.client.auth.generation || controller.signal.aborted) {
              return;
            }
            const deliveryId = deliveryCursor(message);
            if (deliveryId === undefined || (lastEventId !== undefined && BigInt(deliveryId) <= BigInt(lastEventId))) {
              continue;
            }
            // Cursor messages move a resume position even when the server did
            // not expose a matching record to this user.
            lastEventId = deliveryId;
            if (message.event === "cursor") {
              // An advancing checkpoint shows the server is delivering.
              reconnects = 0;
              continue;
            }
            const event = recordEvent(message, deliveryId);
            if (!event || deliveredEventIDs.has(event.eventId)) {
              continue;
            }
            deliveredEventIDs.add(event.eventId);
            if (deliveredEventIDs.size > 1_000) {
              deliveredEventIDs.delete(deliveredEventIDs.values().next().value!);
            }
            reconnects = 0;
            yield event;
          }
          throw new PgBaseError(0, "realtime_stream_ended");
        } catch (error) {
          if (controller.signal.aborted || generation !== this.client.auth.generation) {
            return;
          }
          if (error instanceof PgBaseError && ([400, 401, 403, 410, 413].includes(error.status) || error.code === "cursor_expired")) throw error;
          // A quiet stream that ran its normal lifetime is not a failed attempt.
          if (establishedAt !== undefined && Date.now() - establishedAt >= healthyStreamMs) reconnects = 0;
          if (reconnects >= maximumReconnects) {
            throw error;
          }
        }

        reconnects += 1;
        const delay = Math.min(initialDelay * 2 ** (reconnects - 1), 10_000);
        await waitForReconnect(delay, controller.signal);
      }
    } finally {
      controller.abort();
      options.signal?.removeEventListener("abort", abort);
      stopOnAuthChange();
    }
  }

  private listPath(query: Query): string {
    const parameters = new URLSearchParams();
    for (const [key, value] of Object.entries(query)) {
      if (key !== "requestKey" && value !== undefined) parameters.set(key, String(value));
    }
    return `${this.path()}${parameters.size ? `?${parameters}` : ""}`;
  }

  private path(id?: string, query?: RecordGetOptions): string {
    const base = `/api/v1/${this.scope}/collections/${encodeURIComponent(this.collection)}/records`;
    if (id === undefined) {
      const parameters = new URLSearchParams();
      if (query?.fields !== undefined) parameters.set("fields", query.fields);
      return parameters.size ? `${base}?${parameters}` : base;
    }
    const parameters = new URLSearchParams();
    if (query?.expand !== undefined) parameters.set("expand", query.expand);
    if (query?.fields !== undefined) parameters.set("fields", query.fields);
    const suffix = parameters.size ? `?${parameters}` : "";
    return `${base}/${encodeURIComponent(id)}${suffix}`;
  }

  private eventsPath(): string {
    return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/events`;
  }

  private recordResponse(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<RecordResult<T>> {
    return inAuthScope(this.client.auth, async () => {
      const response = await this.client._response<T>(path, init, signal, requestKey);
      return { record: response.body, etag: response.etag };
    });
  }

  private mutationResponse(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<RecordMutationResult<T>> {
    return inAuthScope(this.client.auth, async () => {
      const { body, etag, enrichmentFailed } = await this.client._response<T | { id: string }>(path, init, signal, requestKey);
      return enrichmentFailed
        ? { record: body as { id: string }, etag, enrichmentFailed }
        : { record: body as T, etag };
    });
  }

  private recordJSONResponse(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<RecordJSONResult> {
    return inAuthScope(this.client.auth, async () => {
      const response = await this.client._responseText(path, init, signal, requestKey);
      const result: RecordJSONResult = { recordJSON: response.body, etag: response.etag };
      if (response.enrichmentFailed) result.enrichmentFailed = true;
      return result;
    });
  }
}

function recordGetArguments<T extends RecordGetOptions = RecordGetOptions>(
  optionsOrSignal?: T | AbortSignal,
  signal?: AbortSignal,
): [T | undefined, AbortSignal | undefined] {
  if (optionsOrSignal && "aborted" in optionsOrSignal) return [undefined, optionsOrSignal];
  return [optionsOrSignal as T | undefined, signal];
}

function oauthStartArguments(optionsOrSignal?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): [{ requireCodeVerifier?: true }, AbortSignal | undefined] {
  if (optionsOrSignal && "aborted" in optionsOrSignal) return [{}, optionsOrSignal];
  // Servers before the opt-in reject unknown keys, so the key is sent only when requested.
  return [optionsOrSignal?.requireCodeVerifier ? { requireCodeVerifier: true } : {}, signal];
}

function authFieldsPath(path: string, query?: Pick<Query, "fields">): string {
  return query?.fields === undefined ? path : `${path}?fields=${encodeURIComponent(query.fields)}`;
}

export class Files {
  constructor(private readonly client: PgBaseClient, private readonly collection: string, private readonly recordID: string) {}

  list(field: string, signal?: AbortSignal): Promise<{ items: FileInfo[] }> {
    return this.client._request(this.fieldPath(field), {}, signal);
  }

  async upload(field: string, file: Blob, filename: string, signal?: AbortSignal): Promise<FileInfo> {
    const generation = this.client.auth.generation;
    try {
      const basename = uploadBasename(filename);
      if (basename === "") throw new PgBaseError(0, "invalid_file");
      const bytes = await uploadStep(signal, () => file.arrayBuffer());
      assertAuthGeneration(this.client.auth, generation);
      const digest = await uploadStep(signal, () => crypto.subtle.digest("SHA-256", bytes));
      assertAuthGeneration(this.client.auth, generation);
      if (signal?.aborted) throw uploadAbortReason(signal);
      const body = new FormData();
      body.append("file", file, basename);
      const result = await this.client._request<FileInfo>(this.fieldPath(field), {
        method: "POST",
        headers: {
          "X-PgBase-File-Size": String(file.size),
          "X-PgBase-File-SHA256": hex(new Uint8Array(digest)),
        },
        body,
      }, signal);
      assertAuthGeneration(this.client.auth, generation);
      return result;
    } catch (error) {
      assertAuthGeneration(this.client.auth, generation);
      throw error;
    }
  }

  delete(fileID: string, signal?: AbortSignal): Promise<void> {
    return this.client._request(this.filePath(fileID), { method: "DELETE" }, signal);
  }

  mintDownloadToken(fileID: string, variant = "original", signal?: AbortSignal): Promise<{ token: string }> {
    return this.client._request(`${this.filePath(fileID)}/token`, { method: "POST", body: JSON.stringify({ variant }) }, signal);
  }

  /**
   * Fetches a protected file's bytes with the current bearer and a token from
   * `mintDownloadToken`. Show it with `URL.createObjectURL(blob)`. Each call is
   * independent: identical downloads do not cancel each other.
   */
  download(fileID: string, token: string, variant = "original", signal?: AbortSignal): Promise<Blob> {
    const url = new URL(this.downloadURL(fileID, token, variant));
    return this.client._blob(`${url.pathname}${url.search}`, {}, signal, null);
  }

  /**
   * The download URL still needs the `Authorization` bearer: it works with
   * `fetch` but not as a plain `<img src>`, `<a href>` or `window.open`
   * target. Use `download` for those, or `FileInfo.publicUrl` for public files.
   */
  downloadURL(fileID: string, token: string, variant = "original"): string {
    const url = new URL(this.filePath(fileID), this.client.baseURL);
    url.searchParams.set("token", token);
    if (variant !== "original") url.searchParams.set("variant", variant);
    return url.toString();
  }

  private fieldPath(field: string): string {
    return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/records/${encodeURIComponent(this.recordID)}/files/${encodeURIComponent(field)}`;
  }

  private filePath(fileID: string): string {
    return `/api/v1/user/files/${encodeURIComponent(fileID)}`;
  }
}

// Strip paths before FormData serialization. MIME parsers can treat a backslash
// before punctuation in a quoted filename as an escape.
function uploadBasename(filename: string): string {
  return filename.slice(Math.max(filename.lastIndexOf("/"), filename.lastIndexOf("\\")) + 1);
}

// Neither Blob.arrayBuffer nor SubtleCrypto.digest accepts a signal. Stop waiting
// on cancellation and never start the next step when the pending work finishes.
async function uploadStep<T>(signal: AbortSignal | undefined, start: () => Promise<T>): Promise<T> {
  if (!signal) return start();
  if (signal.aborted) throw uploadAbortReason(signal);
  let abort!: () => void;
  try {
    return await new Promise<T>((resolve, reject) => {
      abort = () => reject(uploadAbortReason(signal));
      signal.addEventListener("abort", abort, { once: true });
      start().then(resolve, reject);
    });
  } finally { signal.removeEventListener("abort", abort); }
}

function uploadAbortReason(signal: AbortSignal): unknown {
  return signal.reason === undefined ? new DOMException("aborted", "AbortError") : signal.reason;
}

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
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
