import type { PgBaseClient } from "./index.js";
export type ResponseWithMetadata<T> = {
    body: T;
    etag?: string;
    enrichmentFailed?: true;
};
/** Owns cancellation keys and response lifetimes for a single user client. */
export declare class RequestTransport {
    private readonly client;
    private readonly fetcher;
    private readonly requestControllers;
    constructor(client: Pick<PgBaseClient, "baseURL" | "auth" | "autoCancellation">, fetcher: typeof fetch);
    cancelRequest(requestKey: string): void;
    cancelAllRequests(): void;
    json<T>(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<T>>;
    text(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<string>>;
    blob(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<Blob>>;
    private readResponse;
    eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response>;
    private fetchResponse;
    private keyedSignal;
}
