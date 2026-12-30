import { inAuthScope } from "./auth-scope.js";
import { requestOptions, withRecordOptions } from "./request-options.js";
import { canonicalDeliveryCursor, deliveryCursor, healthyStreamMs, parseEventStream, recordEvent, waitForReconnect } from "./sse.js";
import { PgBaseError } from "./types.js";
function recordScope(scope) {
    if (scope === undefined || scope === "user" || scope === "public")
        return scope ?? "user";
    throw new PgBaseError(0, "invalid_record_scope");
}
export function batchPath(scope) {
    return `/api/v1/${recordScope(scope)}/collections/batch`;
}
/** `I` is the create input; it defaults to the untyped mutation of `T`. */
export class Records {
    client;
    collection;
    scope;
    constructor(client, collection, scope) {
        this.client = client;
        this.collection = collection;
        this.scope = recordScope(scope);
    }
    list(query = {}, signal) {
        return this.client._request(this.listPath(query), {}, signal, query.requestKey);
    }
    /** Returns the complete { items, nextCursor? } JSON envelope without parsing numbers. */
    listJSON(query = {}, signal) {
        return inAuthScope(this.client.auth, async () => (await this.client._responseText(this.listPath(query), {}, signal, query.requestKey)).body);
    }
    /**
     * Lists a numbered PocketBase-compatible page. This is intentionally
     * separate from [list], whose cursor contract remains native PgBase.
     */
    getList(page = 1, perPage = 30, options = {}, signal) {
        const parameters = new URLSearchParams({ compat: "pocketbase", page: String(page), perPage: String(perPage) });
        return this.client._request(this.listPath(options, parameters), {}, signal, options.requestKey);
    }
    get(id, optionsOrSignal, signal) {
        const [options, requestSignal] = requestOptions(optionsOrSignal, signal);
        return inAuthScope(this.client.auth, async () => (await this.getWithETag(id, options, requestSignal)).record);
    }
    getWithETag(id, optionsOrSignal, signal) {
        const args = this.prepare({ method: "GET", id }, optionsOrSignal, signal);
        return inAuthScope(this.client.auth, async () => {
            const { body, etag } = await this.client._response(...args);
            return { record: body, etag };
        });
    }
    getJSON(id, optionsOrSignal, signal) {
        return this.recordJSONResponse(this.prepare({ method: "GET", id }, optionsOrSignal, signal));
    }
    create(data, idempotencyKey, options, signal) {
        return inAuthScope(this.client.auth, async () => (await this.createWithETag(data, idempotencyKey, options, signal)).record);
    }
    createWithETag(data, idempotencyKey, options, signal) {
        return this.mutationResponse(this.prepare({ method: "POST", idempotencyKey, body: JSON.stringify(data) }, options, signal));
    }
    /** Sends a JSON object verbatim; retry an uncertain create with the same body and key. */
    createJSON(recordJSON, idempotencyKey, options, signal) {
        return this.recordJSONResponse(this.prepare({ method: "POST", idempotencyKey, body: recordJSON }, options, signal));
    }
    update(id, data, etag, options, signal) {
        return inAuthScope(this.client.auth, async () => (await this.updateWithETag(id, data, etag, options, signal)).record);
    }
    updateWithETag(id, data, etag, options, signal) {
        return this.mutationResponse(this.prepare({ method: "PATCH", id, etag, body: JSON.stringify(data) }, options, signal));
    }
    /** Sends a record update JSON object verbatim with the current record ETag. */
    updateJSON(id, recordJSON, etag, options, signal) {
        return this.recordJSONResponse(this.prepare({ method: "PATCH", id, etag, body: recordJSON }, options, signal));
    }
    remove(id, etag, signal) {
        return this.client._request(this.path(id), {
            method: "DELETE",
            headers: { "If-Match": etag },
        }, signal);
    }
    async *events(options = {}) {
        if (this.scope !== "user")
            throw new PgBaseError(0, "unsupported_record_scope", { scope: ["Record event streams are user-only; use realtime.subscribe as a guest."] });
        if (options.fields)
            throw new PgBaseError(0, "unsupported_event_projection", { fields: ["Metadata events do not contain records; use realtime.subscribe for projected record payloads."] });
        if (options.maxReconnects !== undefined && (!Number.isInteger(options.maxReconnects) || options.maxReconnects < 0))
            throw new PgBaseError(0, "invalid_reconnect_options");
        if (options.reconnectDelayMs !== undefined && (!Number.isFinite(options.reconnectDelayMs) || options.reconnectDelayMs < 0))
            throw new PgBaseError(0, "invalid_reconnect_options");
        let lastEventId = options.lastEventId === undefined ? undefined : canonicalDeliveryCursor(options.lastEventId);
        const generation = this.client.auth.generation;
        const controller = new AbortController();
        const stopOnAuthChange = this.client.auth._onChange((nextGeneration) => {
            if (nextGeneration !== generation) {
                controller.abort();
            }
        });
        const abort = () => controller.abort();
        if (options.signal?.aborted)
            abort();
        else
            options.signal?.addEventListener("abort", abort, { once: true });
        const maximumReconnects = options.maxReconnects ?? 5;
        const initialDelay = options.reconnectDelayMs ?? 250;
        let reconnects = 0;
        const deliveredEventIDs = new Set();
        try {
            while (!controller.signal.aborted && generation === this.client.auth.generation) {
                let establishedAt;
                try {
                    const response = await this.client._eventStream(this.eventsPath(), lastEventId, controller.signal);
                    establishedAt = Date.now();
                    for await (const message of parseEventStream(response.body, controller.signal)) {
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
                            deliveredEventIDs.delete(deliveredEventIDs.values().next().value);
                        }
                        reconnects = 0;
                        yield event;
                    }
                    throw new PgBaseError(0, "realtime_stream_ended");
                }
                catch (error) {
                    if (controller.signal.aborted || generation !== this.client.auth.generation) {
                        return;
                    }
                    if (error instanceof PgBaseError && ([400, 401, 403, 410, 413].includes(error.status) || error.code === "cursor_expired"))
                        throw error;
                    // A quiet stream that ran its normal lifetime is not a failed attempt.
                    if (establishedAt !== undefined && Date.now() - establishedAt >= healthyStreamMs)
                        reconnects = 0;
                    if (reconnects >= maximumReconnects) {
                        throw error;
                    }
                }
                reconnects += 1;
                const delay = Math.min(initialDelay * 2 ** (reconnects - 1), 10_000);
                await waitForReconnect(delay, controller.signal);
            }
        }
        finally {
            controller.abort();
            options.signal?.removeEventListener("abort", abort);
            stopOnAuthChange();
        }
    }
    listPath(query, parameters = new URLSearchParams()) {
        for (const [key, value] of Object.entries(query)) {
            if (key !== "requestKey" && value !== undefined)
                parameters.set(key, String(value));
        }
        return `${this.path()}${parameters.size ? `?${parameters}` : ""}`;
    }
    path(id, query) {
        const base = `/api/v1/${this.scope}/collections/${encodeURIComponent(this.collection)}/records`;
        return id === undefined
            ? withRecordOptions(base, { fields: query?.fields })
            : withRecordOptions(`${base}/${encodeURIComponent(id)}`, query);
    }
    // Both exact-JSON and typed methods must send the same URL, precondition
    // headers and cancellation key. Only serialization and decoding differ.
    prepare(action, options, signal) {
        const [query, requestSignal] = requestOptions(options, signal);
        const id = action.method === "POST" ? undefined : action.id;
        const init = {};
        if (action.method !== "GET") {
            init.method = action.method;
            init.body = action.body;
            init.headers = action.method === "POST"
                ? { "Idempotency-Key": action.idempotencyKey }
                : { "If-Match": action.etag };
        }
        return [this.path(id, query), init, requestSignal, query?.requestKey];
    }
    eventsPath() {
        return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/events`;
    }
    mutationResponse(args) {
        return inAuthScope(this.client.auth, async () => {
            const { body, etag, enrichmentFailed } = await this.client._response(...args);
            return enrichmentFailed
                ? { record: body, etag, enrichmentFailed }
                : { record: body, etag };
        });
    }
    recordJSONResponse(args) {
        return inAuthScope(this.client.auth, async () => {
            const response = await this.client._responseText(...args);
            const result = { recordJSON: response.body, etag: response.etag };
            if (response.enrichmentFailed)
                result.enrichmentFailed = true;
            return result;
        });
    }
}
