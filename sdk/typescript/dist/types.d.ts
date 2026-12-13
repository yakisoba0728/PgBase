export type User = {
    id: string;
    email: string;
    createdAt: string;
    verified?: boolean;
    emailVisibility?: boolean;
    authCollectionId?: string;
    authCollection?: string;
};
export type UserSession = {
    token?: string;
    user: User;
    expiresAt: string;
    impersonated?: boolean;
    impersonatingAdministratorId?: string;
};
export type GeoPoint = {
    lon: number;
    lat: number;
};
export type RecordData = Record<string, unknown>;
/** One collection of a generated `Collections` map: its record and create input types. A view's create is `never`. */
export type CollectionTypes = {
    record: RecordData;
    create: RecordData;
};
/**
 * Collection name to types, as `pgbase schema types --lang ts` generates it.
 * Pass it as `new PgBaseClient<Collections>(url)` so `records("posts")` infers the record type.
 */
export type CollectionTypeMap = {
    [collection: string]: CollectionTypes;
};
/** The create input a typed collection accepts: its generated create type plus mutation modifiers. */
export type CollectionCreateInput<E extends CollectionTypes> = E["create"] & RecordModifiers;
/** A PATCH can omit any writable field. Its ID always comes from the URL. */
export type RecordUpdateInput<I> = [I] extends [never] ? never : Partial<Omit<I, "id">> & RecordModifiers & {
    id?: never;
};
/** Values accepted by [PgBaseClient.filter] placeholder substitution. */
export type FilterParams = Record<string, unknown>;
/** `totalItems` is present only when the list asked for `total`; it stops at 10,000 with `totalCapped`. */
export type RecordPage<T extends RecordData> = {
    items: T[];
    nextCursor?: string;
    totalItems?: number;
    totalCapped?: boolean;
};
/** Options for the PocketBase offset-pagination compatibility endpoint. */
export type PocketBaseListOptions = Pick<Query, "filter" | "sort" | "expand" | "fields" | "requestKey"> & {
    skipTotal?: boolean;
};
/** PocketBase's page-number list envelope. A skipped count is represented by -1. */
export type PocketBasePage<T extends RecordData> = {
    page: number;
    perPage: number;
    totalItems: number;
    totalPages: number;
    items: T[];
};
/** Record input may include mutation modifier keys such as `score+`, `+tags`, and `tags-`. */
export type RecordModifiers = {
    [key: `${string}+`]: unknown;
    [key: `+${string}`]: unknown;
    [key: `${string}-`]: unknown;
};
/** An explicit ID is accepted when the collection uses text record identities. */
export type RecordMutation<T extends RecordData> = Omit<T, "id"> & {
    id?: string;
} & RecordModifiers;
export type RecordResult<T extends RecordData> = {
    record: T;
    etag?: string;
};
/** A committed write can return only its ID when response enrichment fails. */
export type RecordMutationResult<T extends RecordData> = (RecordResult<T> & {
    enrichmentFailed?: never;
}) | (RecordResult<{
    id: string;
}> & {
    enrichmentFailed: true;
});
/** The record response body, left unparsed to preserve exact numbers. */
export type RecordJSONResult = {
    recordJSON: string;
    etag?: string;
    enrichmentFailed?: true;
};
export type Query = {
    filter?: string;
    sort?: string;
    expand?: string;
    /** Comma-separated record fields to return. */
    fields?: string;
    cursor?: string;
    limit?: number;
    /** Adds a bounded count of all matching records (`totalItems`); ask on the first page only. */
    total?: true;
    /** A custom cancellation group; null keeps this request independent. Never sent to the server. */
    requestKey?: string | null;
};
/** Options accepted by a single-record read. */
export type RecordGetOptions = Pick<Query, "expand" | "fields" | "requestKey">;
/** Options accepted by record mutations. */
export type RecordWriteOptions = Pick<Query, "fields" | "requestKey">;
/** Custom signup fields go in the request body; `fields` remains response projection. */
export type AuthCreationOptions<T extends RecordData = RecordData> = RecordWriteOptions & {
    profile?: T;
};
/** `requireCodeVerifier` binds completion to the `codeVerifier` returned by start/link. */
export type OAuthStartOptions = {
    requireCodeVerifier?: boolean;
};
/** `codeVerifier` is the value returned by start/link; it must match whenever sent. */
export type OAuthCompleteOptions<T extends RecordData = RecordData> = AuthCreationOptions<T> & {
    codeVerifier?: string;
};
/**
 * Which record routes a client uses. `user` (the default) sends the signed-in
 * user's bearer to `/api/v1/user/...`; `public` calls the anonymous
 * `/api/v1/public/...` routes without any Authorization header, so a signed-out
 * visitor can read or write a collection that opted in to anonymous access.
 */
export type RecordScope = "user" | "public";
export type RecordsOptions = {
    scope?: RecordScope;
};
export type BatchOptions = Pick<Query, "fields" | "requestKey"> & {
    scope?: RecordScope;
};
export type RecordEvent = {
    /** Durable outbox event UUID, distinct from the SSE delivery cursor. */
    eventId: string;
    /** Monotonic decimal SSE delivery cursor. */
    deliveryId: string;
    collection: string;
    recordId: string;
    operation: string;
    version: number;
};
export type EventOptions = {
    /** @deprecated Metadata events have no record projection. Use realtime.subscribe for record payloads. Nonempty values reject locally. */
    fields?: string;
    lastEventId?: string | number;
    signal?: AbortSignal;
    maxReconnects?: number;
    reconnectDelayMs?: number;
};
/** Reconnect policy for the shared realtime session. */
export type RealtimeSubscriptionOptions = Pick<EventOptions, "maxReconnects" | "reconnectDelayMs">;
/** Shared-session lifecycle snapshot; listener failures leave the current state intact. */
export type RealtimeStatus = Readonly<{
    state: "connecting" | "connected" | "reconnecting" | "stopped";
    attempt: number;
    lastEventId?: string;
    reason?: "unsubscribed" | "terminal" | "exhausted" | "reset";
    error?: unknown;
    source?: "transport" | "listener";
    topic?: string;
}>;
/** A collection record event. */
export type RealtimeEvent<T extends RecordData = RecordData> = {
    action: "create" | "update" | "delete";
    record: T;
    topic: string;
};
/** An application topic event. Its payload is arbitrary valid JSON. */
export type RealtimeCustomEvent = {
    topic: string;
    data: unknown;
};
export type RealtimeSubscriptionEvent<T extends RecordData = RecordData> = RealtimeEvent<T> | RealtimeCustomEvent;
export type RequestOptions = {
    signal?: AbortSignal;
    requestKey?: string | null;
};
/** Opens the provider URL using a browser popup, redirect, or mobile launcher. */
export type OAuthLaunchOptions = {
    open(url: string): void | Promise<void>;
};
export type OAuthBrowserAdapter = OAuthLaunchOptions & {
    waitForCallback(signal?: AbortSignal): Promise<string | URL>;
    close?(): void;
};
export type BatchOperation<T extends RecordData = RecordData> = {
    operation: "create";
    collection: string;
    input: RecordMutation<T>;
    idempotencyKey?: string;
} | {
    operation: "update";
    collection: string;
    id: string;
    input: Partial<T> & RecordModifiers;
    ifMatch?: string;
} | BatchUpsertOperation<T> | {
    operation: "delete";
    collection: string;
    id: string;
    ifMatch?: string;
};
/** An atomic PUT-equivalent batch operation: creates the ID when absent, otherwise updates it. */
export type BatchUpsertOperation<T extends RecordData = RecordData> = {
    operation: "upsert";
    collection: string;
    id: string;
    input: Partial<T> & RecordModifiers;
    ifMatch?: string;
};
export type BatchResult<T extends RecordData = RecordData> = {
    eventId: string;
    record?: T;
    etag?: string;
    version?: number;
};
export type BatchHTTPRequest<T extends RecordData = RecordData> = {
    method: "POST" | "PATCH" | "PUT" | "DELETE";
    url: string;
    body?: Partial<T> & RecordModifiers;
    headers?: Record<string, string>;
};
export type BatchHTTPResult<T extends RecordData = RecordData> = {
    status: number;
    headers?: Record<string, string>;
    body?: T;
    eventId: string;
    etag?: string;
    version?: number;
};
export type BatchFilePart = {
    blob: Blob;
    filename: string;
};
/** File fields are absent from generated record types. Only multipart batches can bind file parts. */
export type BatchFileReference = {
    $file: string;
    $replaces?: string;
};
export type BatchMultipartRequest<T extends RecordData = RecordData> = Omit<BatchHTTPRequest<T>, "body"> & {
    body?: NonNullable<BatchHTTPRequest<T>["body"]> | Record<string, BatchFileReference | {
        $file: string;
    }[]>;
};
export type FileInfo = {
    id: string;
    field: string;
    filename: string;
    contentType: string;
    size: number;
    thumbnail: boolean;
    protected?: boolean;
    publicUrl?: string;
};
export type MFAChallenge = {
    challengeToken: string;
    expiresAt: string;
};
/** Enabled sign-in methods for one explicit public auth collection. */
export type AuthMethods = {
    passwordEnabled: boolean;
    otpEnabled: boolean;
    mfaEnabled: boolean;
    oauthProviders: string[];
    oauth2: {
        enabled: boolean;
        providers: Array<{
            name: string;
            startEndpoint: string;
        }>;
    };
};
export type OAuthStart = {
    authorizationUrl: string;
    expiresAt: string;
    state: string;
    codeVerifier: string;
    codeChallenge: string;
    codeChallengeMethod: string;
};
export declare class PgBaseError extends Error {
    readonly status: number;
    readonly code: string;
    readonly details: Record<string, string[]>;
    readonly etag?: string | undefined;
    readonly retryAfter?: string | undefined;
    /** The server's request ID (error envelope or `X-Request-ID`), for matching the server request log. */
    readonly requestId?: string | undefined;
    constructor(status: number, code: string, details?: Record<string, string[]>, etag?: string | undefined, retryAfter?: string | undefined, 
    /** The server's request ID (error envelope or `X-Request-ID`), for matching the server request log. */
    requestId?: string | undefined);
}
export declare class MFAChallengeError extends PgBaseError {
    readonly challenge: MFAChallenge;
    constructor(status: number, code: string, details: Record<string, string[]>, challenge: MFAChallenge, metadata?: Pick<PgBaseError, "etag" | "retryAfter" | "requestId">);
}
