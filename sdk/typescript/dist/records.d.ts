import type { PgBaseClient } from "./index.js";
import { type Projected, type ProjectionOptions } from "./request-options.js";
import type { EventOptions, PocketBaseListOptions, PocketBasePage, Query, RecordData, RecordEvent, RecordGetOptions, RecordJSONResult, RecordMutation, RecordMutationResult, RecordPage, RecordResult, RecordScope, RecordUpdateInput, RecordWriteOptions } from "./types.js";
export declare function batchPath(scope: RecordScope | undefined): string;
/** `I` is the create input; it defaults to the untyped mutation of `T`. */
export declare class Records<T extends RecordData, I = RecordMutation<T>> {
    private readonly client;
    private readonly collection;
    readonly scope: RecordScope;
    constructor(client: PgBaseClient, collection: string, scope?: RecordScope);
    list<F extends string = "">(query?: ProjectionOptions<Query, F>, signal?: AbortSignal): Promise<RecordPage<Projected<T, F>>>;
    /** Returns the complete { items, nextCursor? } JSON envelope without parsing numbers. */
    listJSON(query?: Query, signal?: AbortSignal): Promise<string>;
    /**
     * Lists a numbered PocketBase-compatible page. This is intentionally
     * separate from [list], whose cursor contract remains native PgBase.
     */
    getList<F extends string = "">(page?: number, perPage?: number, options?: ProjectionOptions<PocketBaseListOptions, F>, signal?: AbortSignal): Promise<PocketBasePage<Projected<T, F>>>;
    get(id: string, signal?: AbortSignal): Promise<T>;
    get<F extends string = "">(id: string, options?: ProjectionOptions<RecordGetOptions, F>, signal?: AbortSignal): Promise<Projected<T, F>>;
    getWithETag(id: string, signal?: AbortSignal): Promise<RecordResult<T>>;
    getWithETag<F extends string = "">(id: string, options?: ProjectionOptions<RecordGetOptions, F>, signal?: AbortSignal): Promise<RecordResult<Projected<T, F>>>;
    /** Returns the complete record JSON and ETag without parsing numbers. */
    getJSON(id: string, signal?: AbortSignal): Promise<RecordJSONResult>;
    getJSON(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordJSONResult>;
    /** Returns the response body. Use createWithETag to detect an ID-only committed write. */
    create<F extends string = "">(data: I, idempotencyKey: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<Projected<T, F>>;
    createWithETag<F extends string = "">(data: I, idempotencyKey: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<Projected<T, F>>>;
    /** Sends a JSON object verbatim; retry an uncertain create with the same body and key. */
    createJSON(recordJSON: string, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult>;
    /** Returns the response body. Use updateWithETag to detect an ID-only committed write. */
    update<F extends string = "">(id: string, data: RecordUpdateInput<I>, etag: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<Projected<T, F>>;
    updateWithETag<F extends string = "">(id: string, data: RecordUpdateInput<I>, etag: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<Projected<T, F>>>;
    /** Sends a record update JSON object verbatim with the current record ETag. */
    updateJSON(id: string, recordJSON: string, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult>;
    remove(id: string, etag: string, signal?: AbortSignal): Promise<void>;
    events(options?: EventOptions): AsyncGenerator<RecordEvent>;
    private listPath;
    private path;
    private prepare;
    private eventsPath;
    private mutationResponse;
    private recordJSONResponse;
}
