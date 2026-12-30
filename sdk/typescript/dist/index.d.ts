export * from "./types.js";
export * from "./auth-store.js";
export * from "./admin.js";
export { AuthRealm, OAuthCallbackError } from "./auth-protocol.js";
export { Files } from "./files.js";
export { Records } from "./records.js";
export { RealtimeService } from "./realtime.js";
export { browserAuthStorage } from "./state-storage.js";
export type { AuthState, AuthStateStorage, StorageEventSource } from "./state-storage.js";
import { AuthRealm } from "./auth-protocol.js";
import { AuthStore } from "./auth-store.js";
import { Files } from "./files.js";
import { RealtimeService } from "./realtime.js";
import { Records } from "./records.js";
import { type ProjectionOptions } from "./request-options.js";
import { type ResponseWithMetadata } from "./transport.js";
import type { AuthCreationOptions, BatchFilePart, BatchHTTPRequest, BatchHTTPResult, BatchMultipartRequest, BatchOperation, BatchOptions, BatchResult, CollectionCreateInput, CollectionTypeMap, FilterParams, Query, RecordData, RecordGetOptions, RecordScope, RecordsOptions, RecordWriteOptions, RequestOptions, UserSession } from "./types.js";
/**
 * `C` maps collection names to generated record types (`pgbase schema types --lang ts`).
 * Without it every collection is untyped, exactly as before.
 */
export declare class PgBaseClient<C extends CollectionTypeMap = Record<never, never>> {
    readonly baseURL: string;
    readonly auth: AuthStore;
    readonly realtime: RealtimeService;
    private readonly transport;
    private readonly sessions;
    /** Cancel older reads with the same request URL, or requests with an explicit key. */
    autoCancellation: boolean;
    constructor(baseURL: string, options?: {
        fetch?: typeof fetch;
        auth?: AuthStore;
    });
    register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    /** Binds authentication calls to an explicit auth realm without changing record APIs. */
    realm(name: string): AuthRealm;
    login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    session(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
    logout(signal?: AbortSignal): Promise<void>;
    /** Internal session rotation/logout ordering shared by public and realm auth. */
    _refresh(path: string, signal?: AbortSignal): Promise<UserSession>;
    _logout(path: string, signal?: AbortSignal): Promise<void>;
    /** Clears the local session once the server confirms the change or the outcome is unknown. */
    changePassword(currentPassword: string, newPassword: string, signal?: AbortSignal): Promise<void>;
    requestPasswordReset(email: string, signal?: AbortSignal): Promise<void>;
    requestOTP(email: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<{
        otpId: string;
        expiresAt: string;
    }>>;
    completeOTP(otpId: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
    confirmPasswordReset(token: string, newPassword: string, signal?: AbortSignal): Promise<void>;
    requestVerification(signal?: AbortSignal): Promise<void>;
    confirmVerification(token: string, signal?: AbortSignal): Promise<void>;
    requestEmailChange(currentPassword: string, newEmail: string, signal?: AbortSignal): Promise<void>;
    /** Clears the local session once the server confirms the change or the outcome is unknown. */
    confirmEmailChange(token: string, signal?: AbortSignal): Promise<void>;
    /**
     * The server revokes sessions only when the change commits. A definite
     * 4xx rejection keeps the local session; success, a 5xx or a transport
     * failure (where the change may have committed) clears it.
     */
    private clearAfter;
    /**
     * A collection named in the client's `Collections` map uses its generated
     * record and create types. `{ scope: "public" }` uses the anonymous record
     * routes without the bearer.
     */
    records<K extends keyof C & string>(collection: K, options?: RecordsOptions): Records<C[K]["record"], CollectionCreateInput<C[K]>>;
    records<T extends RecordData = RecordData>(collection: string, options?: RecordsOptions): Records<T>;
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
    filter(expression: string, params?: FilterParams): string;
    batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: ProjectionOptions<BatchOptions, ""> | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchResult<T>[];
    }>;
    batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchResult<Partial<T>>[];
    }>;
    batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: ProjectionOptions<BatchOptions, ""> | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchHTTPResult<T>[];
    }>;
    batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchHTTPResult<Partial<T>>[];
    }>;
    private submitBatch;
    /** The `requests` part is always sent before the file parts, as anonymous batches require. */
    batchMultipart<T extends RecordData = RecordData>(requests: BatchMultipartRequest<T>[], files: Record<string, BatchFilePart>, options?: AbortSignal | {
        signal?: AbortSignal;
        scope?: RecordScope;
    }): Promise<{
        results: BatchHTTPResult<T>[];
    }>;
    files(collection: string, recordID: string): Files;
    completeMFA(challengeToken: string, code: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
    beginTOTPEnrollment(currentPassword: string, signal?: AbortSignal): Promise<{
        secret: string;
        otpAuthUrl: string;
    }>;
    confirmTOTPEnrollment(code: string, signal?: AbortSignal): Promise<{
        codes: string[];
    }>;
    disableTOTP(currentPassword: string, code: string, signal?: AbortSignal): Promise<void>;
    /**
     * Reads every matching record, one cursor page at a time. Pages default to
     * the server's 200-row maximum; `query.limit` overrides it. The server still
     * shortens a page that would exceed its response budget.
     */
    iterate<T extends RecordData>(collection: string, query?: ProjectionOptions<Query, "">, signal?: AbortSignal): AsyncGenerator<T>;
    iterate<T extends RecordData>(collection: string, query?: Query, signal?: AbortSignal): AsyncGenerator<Partial<T>>;
    _request<T>(path: string, init?: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<T>;
    /** Cancels an in-flight request started with this key. */
    cancelRequest(requestKey: string): void;
    /** Cancels every keyed in-flight request. */
    cancelAllRequests(): void;
    /** Low-level request; null disables cancellation and a string supplies an explicit key. */
    send<T>(path: string, init?: RequestInit, options?: RequestOptions): Promise<T>;
    _response<T>(path: string, init?: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<T>>;
    _responseText(path: string, init?: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<string>>;
    /** Reads a binary body (file downloads) under the same auth and error handling as JSON. */
    _blob(path: string, init?: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<Blob>;
    _eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response>;
}
