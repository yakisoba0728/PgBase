import { assertAuthGeneration } from "./auth-scope.js";
import type { PgBaseClient } from "./index.js";
import { errorDetails, responseJSON } from "./response.js";
import { PgBaseError } from "./types.js";

export type ResponseWithMetadata<T> = { body: T; etag?: string; enrichmentFailed?: true };

/** Owns cancellation keys and response lifetimes for a single user client. */
export class RequestTransport {
  private readonly requestControllers = new Map<string, AbortController>();

  constructor(
    private readonly client: Pick<PgBaseClient, "baseURL" | "auth" | "autoCancellation">,
    private readonly fetcher: typeof fetch,
  ) {}

  cancelRequest(requestKey: string): void {
    this.requestControllers.get(requestKey)?.abort();
  }

  cancelAllRequests(): void {
    // Abort listeners can synchronously issue fresh requests.
    const active = [...this.requestControllers.values()];
    this.requestControllers.clear();
    for (const controller of active) controller.abort();
  }

  json<T>(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<T>> {
    return this.readResponse(path, init, signal, requestKey, async (response) =>
      await responseJSON(response, () => { throw new PgBaseError(response.status, "invalid_response_body"); }) as T);
  }

  text(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<string>> {
    return this.readResponse(path, init, signal, requestKey, (response) => response.text());
  }

  blob(path: string, init: RequestInit, signal?: AbortSignal, requestKey?: string | null): Promise<ResponseWithMetadata<Blob>> {
    return this.readResponse(path, init, signal, requestKey, (response) => response.blob(), "*/*");
  }

  private async readResponse<T>(path: string, init: RequestInit, signal: AbortSignal | undefined, requestKey: string | null | undefined, read: (response: Response) => Promise<T>, accept = "application/json"): Promise<ResponseWithMetadata<T>> {
    const generation = this.client.auth.generation;
    const method = (init.method ?? "GET").toUpperCase();
    const key = requestKey === undefined && (method === "GET" || method === "HEAD") ? `${method} ${path}` : requestKey;
    // RequestInit.signal is part of send's public fetch-compatible contract.
    // Both sources stay active when the caller also supplies RequestOptions.
    const keyed = this.keyedSignal(key, signal, init.signal);
    try {
      assertAuthGeneration(this.client.auth, generation);
      const response = await this.fetchResponse(path, init, keyed.signal, accept);
      assertAuthGeneration(this.client.auth, generation);
      const body = await read(response);
      assertAuthGeneration(this.client.auth, generation);
      const result: ResponseWithMetadata<T> = { body, etag: response.headers.get("ETag") ?? undefined };
      if (response.headers.get("PgBase-Enrichment") === "failed") result.enrichmentFailed = true;
      return result;
    } catch (error) {
      assertAuthGeneration(this.client.auth, generation);
      throw error;
    } finally { keyed.cleanup(); }
  }

  async eventStream(path: string, lastEventId: string | undefined, signal?: AbortSignal): Promise<Response> {
    const headers = new Headers();
    if (lastEventId !== undefined) headers.set("Last-Event-ID", lastEventId);
    const response = await this.fetchResponse(path, { headers }, signal, "text/event-stream");
    if (!response.body) throw new PgBaseError(0, "event_stream_unavailable");
    return response;
  }

  private async fetchResponse(path: string, init: RequestInit = {}, signal?: AbortSignal, accept = "application/json"): Promise<Response> {
    const base = new URL(this.client.baseURL);
    const url = new URL(path, base);
    if (url.origin !== base.origin) throw new PgBaseError(0, "invalid_path");
    const headers = new Headers(init.headers);
    headers.set("Accept", accept);
    // Anonymous routes refuse any Authorization header.
    if (this.client.auth.token && !url.pathname.startsWith("/api/v1/public/")) {
      headers.set("Authorization", `Bearer ${this.client.auth.token}`);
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
    const requestKey = key && this.client.autoCancellation ? key : undefined;
    if (!requestKey && sources.length < 2) return { signal: sources[0], cleanup: () => {} };
    const controller = new AbortController();
    if (requestKey) {
      // An abort listener can synchronously start a newer request for this key.
      const previous = this.requestControllers.get(requestKey);
      this.requestControllers.set(requestKey, controller);
      previous?.abort();
    }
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

/** Maps a non-2xx response without losing metadata on malformed JSON. */
async function responseError(response: Response): Promise<PgBaseError> {
  const body = await responseJSON(response, () => undefined);
  const { code, details, requestId, retryAfter } = errorDetails(response, body);
  return new PgBaseError(response.status, code, details, response.headers.get("ETag") ?? undefined, retryAfter, requestId);
}
