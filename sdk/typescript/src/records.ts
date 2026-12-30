import { inAuthScope } from "./auth-scope.js";
import type { PgBaseClient } from "./index.js";
import { requestOptions, withRecordOptions, type Projected, type ProjectionOptions } from "./request-options.js";
import { canonicalDeliveryCursor, deliveryCursor, healthyStreamMs, parseEventStream, recordEvent, waitForReconnect } from "./sse.js";
import { PgBaseError } from "./types.js";
import type {
  EventOptions, PocketBaseListOptions, PocketBasePage, Query, RecordData, RecordEvent,
  RecordGetOptions, RecordJSONResult, RecordMutation, RecordMutationResult, RecordPage,
  RecordResult, RecordScope, RecordUpdateInput, RecordWriteOptions,
} from "./types.js";

function recordScope(scope: RecordScope | undefined): RecordScope {
  if (scope === undefined || scope === "user" || scope === "public") return scope ?? "user";
  throw new PgBaseError(0, "invalid_record_scope");
}

export function batchPath(scope: RecordScope | undefined): string {
  return `/api/v1/${recordScope(scope)}/collections/batch`;
}

type RecordAction =
  | { method: "GET"; id: string }
  | { method: "POST"; body: string; idempotencyKey: string }
  | { method: "PATCH"; id: string; body: string; etag: string };

type RecordRequest = [path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null];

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

  list<F extends string = "">(query: ProjectionOptions<Query, F> = {}, signal?: AbortSignal): Promise<RecordPage<Projected<T, F>>> {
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
  getList<F extends string = "">(page = 1, perPage = 30, options: ProjectionOptions<PocketBaseListOptions, F> = {}, signal?: AbortSignal): Promise<PocketBasePage<Projected<T, F>>> {
    const parameters = new URLSearchParams({ compat: "pocketbase", page: String(page), perPage: String(perPage) });
    return this.client._request(this.listPath(options, parameters), {}, signal, options.requestKey);
  }

  get(id: string, signal?: AbortSignal): Promise<T>;
  get<F extends string = "">(id: string, options?: ProjectionOptions<RecordGetOptions, F>, signal?: AbortSignal): Promise<Projected<T, F>>;
  get(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<Partial<T>> {
    const [options, requestSignal] = requestOptions(optionsOrSignal, signal);
    return inAuthScope(this.client.auth, async () => (await this.getWithETag(id, options, requestSignal)).record);
  }

  getWithETag(id: string, signal?: AbortSignal): Promise<RecordResult<T>>;
  getWithETag<F extends string = "">(id: string, options?: ProjectionOptions<RecordGetOptions, F>, signal?: AbortSignal): Promise<RecordResult<Projected<T, F>>>;
  getWithETag(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<RecordResult<T>> {
    const args = this.prepare({ method: "GET", id }, optionsOrSignal, signal);
    return inAuthScope(this.client.auth, async () => {
      const { body, etag } = await this.client._response<T>(...args);
      return { record: body, etag };
    });
  }

  /** Returns the complete record JSON and ETag without parsing numbers. */
  getJSON(id: string, signal?: AbortSignal): Promise<RecordJSONResult>;
  getJSON(id: string, options?: RecordGetOptions, signal?: AbortSignal): Promise<RecordJSONResult>;
  getJSON(id: string, optionsOrSignal?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    return this.recordJSONResponse(this.prepare({ method: "GET", id }, optionsOrSignal, signal));
  }

  /** Returns the response body. Use createWithETag to detect an ID-only committed write. */
  create<F extends string = "">(data: I, idempotencyKey: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<Projected<T, F>>;
  create(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    return inAuthScope(this.client.auth, async () => (await this.createWithETag(data, idempotencyKey, options, signal)).record as T);
  }

  createWithETag<F extends string = "">(data: I, idempotencyKey: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<Projected<T, F>>>;
  createWithETag(data: I, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>> {
    return this.mutationResponse(this.prepare({ method: "POST", idempotencyKey, body: JSON.stringify(data) }, options, signal));
  }

  /** Sends a JSON object verbatim; retry an uncertain create with the same body and key. */
  createJSON(recordJSON: string, idempotencyKey: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    return this.recordJSONResponse(this.prepare({ method: "POST", idempotencyKey, body: recordJSON }, options, signal));
  }

  /** Returns the response body. Use updateWithETag to detect an ID-only committed write. */
  update<F extends string = "">(id: string, data: RecordUpdateInput<I>, etag: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<Projected<T, F>>;
  update(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T> {
    return inAuthScope(this.client.auth, async () => (await this.updateWithETag(id, data, etag, options, signal)).record as T);
  }

  updateWithETag<F extends string = "">(id: string, data: RecordUpdateInput<I>, etag: string, options?: ProjectionOptions<RecordWriteOptions, F> | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<Projected<T, F>>>;
  updateWithETag(id: string, data: RecordUpdateInput<I>, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordMutationResult<T>> {
    return this.mutationResponse(this.prepare({ method: "PATCH", id, etag, body: JSON.stringify(data) }, options, signal));
  }

  /** Sends a record update JSON object verbatim with the current record ETag. */
  updateJSON(id: string, recordJSON: string, etag: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<RecordJSONResult> {
    return this.recordJSONResponse(this.prepare({ method: "PATCH", id, etag, body: recordJSON }, options, signal));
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

  private listPath(query: Query | PocketBaseListOptions, parameters = new URLSearchParams()): string {
    for (const [key, value] of Object.entries(query)) {
      if (key !== "requestKey" && value !== undefined) parameters.set(key, String(value));
    }
    return `${this.path()}${parameters.size ? `?${parameters}` : ""}`;
  }

  private path(id?: string, query?: RecordGetOptions): string {
    const base = `/api/v1/${this.scope}/collections/${encodeURIComponent(this.collection)}/records`;
    return id === undefined
      ? withRecordOptions(base, { fields: query?.fields })
      : withRecordOptions(`${base}/${encodeURIComponent(id)}`, query);
  }

  // Both exact-JSON and typed methods must send the same URL, precondition
  // headers and cancellation key. Only serialization and decoding differ.
  private prepare(action: RecordAction, options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): RecordRequest {
    const [query, requestSignal] = requestOptions(options, signal);
    const id = action.method === "POST" ? undefined : action.id;
    const init: RequestInit = {};
    if (action.method !== "GET") {
      init.method = action.method;
      init.body = action.body;
      init.headers = action.method === "POST"
        ? { "Idempotency-Key": action.idempotencyKey }
        : { "If-Match": action.etag };
    }
    return [this.path(id, query), init, requestSignal, query?.requestKey];
  }

  private eventsPath(): string {
    return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/events`;
  }

  private mutationResponse(args: RecordRequest): Promise<RecordMutationResult<T>> {
    return inAuthScope(this.client.auth, async () => {
      const { body, etag, enrichmentFailed } = await this.client._response<T | { id: string }>(...args);
      return enrichmentFailed
        ? { record: body as { id: string }, etag, enrichmentFailed }
        : { record: body as T, etag };
    });
  }

  private recordJSONResponse(args: RecordRequest): Promise<RecordJSONResult> {
    return inAuthScope(this.client.auth, async () => {
      const response = await this.client._responseText(...args);
      const result: RecordJSONResult = { recordJSON: response.body, etag: response.etag };
      if (response.enrichmentFailed) result.enrichmentFailed = true;
      return result;
    });
  }
}
