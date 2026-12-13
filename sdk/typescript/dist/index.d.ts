export * from "./types.js";
export * from "./auth-store.js";
export { RealtimeService } from "./realtime.js";
import { AuthStore } from "./auth-store.js";
import { RealtimeService } from "./realtime.js";
import type { AuthCreationOptions, OAuthStartOptions, OAuthCompleteOptions, RecordScope, RecordsOptions } from "./types.js";
import type { UserSession, RecordData, CollectionTypeMap, CollectionCreateInput, FilterParams, RecordPage, PocketBaseListOptions, PocketBasePage, RecordUpdateInput, RecordMutation, RecordResult, RecordMutationResult, RecordJSONResult, Query, RecordGetOptions, RecordWriteOptions, BatchOptions, RecordEvent, EventOptions, RequestOptions, OAuthLaunchOptions, OAuthBrowserAdapter, BatchOperation, BatchResult, BatchHTTPRequest, BatchMultipartRequest, BatchHTTPResult, BatchFilePart, FileInfo, AuthMethods, OAuthStart } from "./types.js";
export * from "./admin.js";
export { browserAuthStorage } from "./state-storage.js";
export type { AuthState, AuthStateStorage, StorageEventSource } from "./state-storage.js";
type ResponseWithMetadata<T> = {
    body: T;
    etag?: string;
    enrichmentFailed?: true;
};
/**
 * `C` maps collection names to generated record types (`pgbase schema types --lang ts`).
 * Without it every collection is untyped, exactly as before.
 */
export declare class PgBaseClient<C extends CollectionTypeMap = Record<never, never>> {
    readonly baseURL: string;
    readonly auth: AuthStore;
    readonly realtime: RealtimeService;
    private readonly fetcher;
    private pendingRefresh?;
    private pendingLogout?;
    private refreshGeneration?;
    private refreshOrigin?;
    private readonly requestControllers;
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
    batch<T extends RecordData = RecordData>(operations: BatchOperation<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchResult<T>[];
    }>;
    batchRequests<T extends RecordData = RecordData>(requests: BatchHTTPRequest<T>[], options?: BatchOptions | AbortSignal, signal?: AbortSignal): Promise<{
        results: BatchHTTPResult<T>[];
    }>;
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
    iterate<T extends RecordData>(collection: string, query?: Query, signal?: AbortSignal): AsyncGenerator<T>;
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
    private readResponse;
    _eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response>;
    private authenticate;
    private request;
    private fetchResponse;
    private keyedSignal;
}
export declare class AuthRealm {
    private readonly client;
    readonly name: string;
    constructor(client: PgBaseClient, name: string);
    private path;
    private authenticate;
    register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    /** Returns the sign-in methods enabled for this auth collection. */
    methods(signal?: AbortSignal): Promise<AuthMethods>;
    /** Rotates the current bearer token after validating its replacement session. */
    refresh(signal?: AbortSignal): Promise<UserSession>;
    session(signal?: AbortSignal): Promise<UserSession>;
    logout(signal?: AbortSignal): Promise<void>;
    requestPasswordReset(email: string, signal?: AbortSignal): Promise<void>;
    requestOTP(email: string, signal?: AbortSignal): Promise<{
        otpId: string;
        expiresAt: string;
    }>;
    completeOTP(otpId: string, code: string, signal?: AbortSignal): Promise<UserSession>;
    profile<T extends RecordData = RecordData>(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    updateProfile<T extends RecordData = RecordData>(profile: T, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    oauthStart(provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart>;
    /** Starts OAuth and delegates browser/popup/deep-link navigation to the host. */
    oauthStartAndOpen(provider: string, redirectUri: string, options: OAuthLaunchOptions & OAuthStartOptions, signal?: AbortSignal): Promise<OAuthStart>;
    oauthWithBrowser<T extends RecordData = RecordData>(provider: string, redirectUri: string, adapter: OAuthBrowserAdapter, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    oauthLink(currentPassword: string, provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart>;
    /** Removes the signed-in user's link to an OAuth provider. */
    oauthUnlink(provider: string, signal?: AbortSignal): Promise<void>;
    /** The signed-in user's stored OAuth avatar; show it with `URL.createObjectURL`. */
    avatar(signal?: AbortSignal): Promise<Blob>;
    oauthComplete<T extends RecordData = RecordData>(provider: string, state: string, code: string, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
    oauthCompleteFromURL<T extends RecordData = RecordData>(provider: string, callbackURL: string | URL, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
}
export declare class OAuthCallbackError extends Error {
    readonly code: string;
    constructor(code: string, message?: string);
}
/** `I` is the create input; it defaults to the untyped mutation of `T`. */
export declare class Records<T extends RecordData, I = RecordMutation<T>> {
    private readonly client;
    private readonly collection;
    readonly scope: RecordScope;
    constructor(client: PgBaseClient, collection: string, scope?: RecordScope);
    list(query?: Query, signal?: AbortSignal): Promise<RecordPage<T>>;
    /** Returns the complete { items, nextCursor? } JSON envelope without parsing numbers. */
    listJSON(query?: Query, signal?: AbortSignal): Promise<string>;
    /**
     * Lists a numbered PocketBase-compatible page. This is intentionally
     * separate from [list], whose cursor contract remains native PgBase.
     */
    getList(page?: number, perPage?: number, options?: PocketBaseListOptions, signal?: AbortSignal): Promise<PocketBasePage<T>>;
    get(id: string, signal?: AbortSignal): Promise<T>;
    get(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<T>;
    getWithETag(id: string, signal?: AbortSignal): Promise<RecordResult<T>>;
    getWithETag(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordResult<T>>;
    /** Returns the complete record JSON and ETag without parsing numbers. */
    getJSON(id: string, signal?: AbortSignal): Promise<RecordJSONResult>;
    getJSON(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordJSONResult>;
    /** Returns the response body. Use createWithETag to detect an ID-only committed write. */
    create(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    createWithETag(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>>;
    /** Sends a JSON object verbatim; retry an uncertain create with the same body and key. */
    createJSON(recordJSON: string, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult>;
    /** Returns the response body. Use updateWithETag to detect an ID-only committed write. */
    update(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    updateWithETag(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>>;
    /** Sends a record update JSON object verbatim with the current record ETag. */
    updateJSON(id: string, recordJSON: string, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult>;
    remove(id: string, etag: string, signal?: AbortSignal): Promise<void>;
    events(options?: EventOptions): AsyncGenerator<RecordEvent>;
    private listPath;
    private path;
    private eventsPath;
    private recordResponse;
    private mutationResponse;
    private recordJSONResponse;
}
export declare class Files {
    private readonly client;
    private readonly collection;
    private readonly recordID;
    constructor(client: PgBaseClient, collection: string, recordID: string);
    list(field: string, signal?: AbortSignal): Promise<{
        items: FileInfo[];
    }>;
    upload(field: string, file: Blob, filename: string, signal?: AbortSignal): Promise<FileInfo>;
    delete(fileID: string, signal?: AbortSignal): Promise<void>;
    mintDownloadToken(fileID: string, variant?: string, signal?: AbortSignal): Promise<{
        token: string;
    }>;
    /**
     * Fetches a protected file's bytes with the current bearer and a token from
     * `mintDownloadToken`. Show it with `URL.createObjectURL(blob)`. Each call is
     * independent: identical downloads do not cancel each other.
     */
    download(fileID: string, token: string, variant?: string, signal?: AbortSignal): Promise<Blob>;
    /**
     * The download URL still needs the `Authorization` bearer: it works with
     * `fetch` but not as a plain `<img src>`, `<a href>` or `window.open`
     * target. Use `download` for those, or `FileInfo.publicUrl` for public files.
     */
    downloadURL(fileID: string, token: string, variant?: string): string;
    private fieldPath;
    private filePath;
}
