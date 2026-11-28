import type { PgBaseClient } from "./index.js";
import { PgBaseError } from "./types.js";
import type { RecordData, RealtimeSubscriptionOptions, RealtimeEvent, RealtimeCustomEvent, RealtimeSubscriptionEvent, RealtimeStatus } from "./types.js";
import { parseEventStream, canonicalDeliveryCursor, waitForReconnect, healthyStreamMs } from "./sse.js";

/** Multiplexes realtime topics over one durable SSE connection. */
export class RealtimeService {
  private readonly listeners = new Map<string, Set<(event: any) => void>>();
  private controller?: AbortController;
  private clientId?: string;
  private lastEventId?: string;
  /** The principal whose session produced lastEventId. */
  private cursorOwner?: string;
  private running?: Promise<void>;
  private readonly queued: QueuedSubscription[] = [];
  private draining = false;
  private syncing: Promise<unknown> = Promise.resolve();
  private ready?: Promise<void>;
  private resolveReady?: () => void;
  private rejectReady?: (error: unknown) => void;
  private readySettled = false;
  private maxReconnects = 5;
  private reconnectDelayMs = 250;
  private readonly observers = new Set<(status: RealtimeStatus) => void | Promise<void>>();
  private currentStatus: RealtimeStatus = Object.freeze({ state: "stopped", attempt: 0 });

  constructor(private readonly client: PgBaseClient) {}

  get status(): RealtimeStatus { return Object.freeze({ ...this.currentStatus, lastEventId: this.lastEventId }); }

  /** Observes the shared session, starting with its current snapshot. */
  onStatus(observer: (status: RealtimeStatus) => void | Promise<void>): () => void {
    this.observers.add(observer);
    this.invokeObserver(observer, this.status);
    return () => { this.observers.delete(observer); };
  }

  /** Stops all subscriptions and forgets the replay cursor for an explicit resync. */
  async resetCursor(): Promise<void> {
    await this.unsubscribe();
    await this.running;
    this.lastEventId = undefined;
    this.notify({ state: "stopped", attempt: 0, reason: "reset" });
  }

  async subscribe(topic: `@${string}`, listener: (event: RealtimeCustomEvent) => void, options?: RealtimeSubscriptionOptions): Promise<() => Promise<void>>;
  async subscribe<T extends RecordData = RecordData>(topic: string, listener: (event: RealtimeEvent<T>) => void, options?: RealtimeSubscriptionOptions): Promise<() => Promise<void>>;
  async subscribe(topic: string, listener: (event: any) => void, options: RealtimeSubscriptionOptions = {}): Promise<() => Promise<void>> {
    return this.subscribeTopics([topic], listener, options);
  }

  /** Registers all topics with one atomic server replacement. */
  subscribeMany(topics: readonly string[], listener: (event: RealtimeSubscriptionEvent) => void, options: RealtimeSubscriptionOptions = {}): Promise<() => Promise<void>> {
    return this.subscribeTopics([...new Set(topics)], listener, options);
  }

  private subscribeTopics(topics: string[], listener: (event: any) => void, options: RealtimeSubscriptionOptions): Promise<() => Promise<void>> {
    return new Promise((resolve, reject) => {
      this.queued.push({ topics, listener, options, generation: this.client.auth.generation, resolve, reject });
      if (!this.draining) void this.drain();
    });
  }

  /**
   * Installs queued subscriptions in call order. Requests that queue behind an
   * in-flight one share a single replacement request. A failed shared
   * replacement leaves the server unchanged, so each request is then retried
   * alone and only the failing one rejects, as if they had run serially.
   */
  private async drain(): Promise<void> {
    this.draining = true;
    try {
      while (this.queued.length) {
        // A connection handshake replaces with its own request's topics only:
        // a denied topic there would stop the whole shared stream.
        const batch = this.queued.splice(0, this.clientId ? this.queued.length : 1).filter((request) => {
          const error = subscriptionRequestError(request, this.client.auth.generation);
          if (error) request.reject(error);
          return !error;
        });
        if (batch.length > 1) {
          const outcomes = await this.subscribeNow(batch, false).catch(() => undefined);
          if (outcomes) {
            batch.forEach((request, index) => settle(request, outcomes[index]!));
            continue;
          }
        }
        for (const request of batch) {
          try { settle(request, (await this.subscribeNow([request], true))[0]!); }
          catch (error) { request.reject(error); }
        }
      }
    } finally { this.draining = false; }
  }

  /**
   * Registers the requests' listeners and replaces the server topic list once.
   * A shared failure rolls every request back; `stopWhenEmpty` is false when
   * the caller retries them, so the stream is not torn down in between.
   */
  private async subscribeNow(requests: QueuedSubscription[], stopWhenEmpty: boolean): Promise<SubscriptionOutcome[]> {
    const { options, generation } = requests[0]!;
    if (this.controller?.signal.aborted && this.running) await this.running;
    // Reinstall established topics first. A denied new topic must not make the
    // reconnect that restores the old topics fail.
    const previousController = this.controller;
    while (this.running && !this.readySettled && !previousController?.signal.aborted) await this.ready;
    if (generation !== this.client.auth.generation || (this.running && previousController?.signal.aborted)) throw new PgBaseError(0, "realtime_unsubscribed");
    const registrations = requests.map(({ topics, listener }) => topics.map((topic) => {
      let set = this.listeners.get(topic);
      if (!set) { set = new Set(); this.listeners.set(topic, set); }
      const added = !set.has(listener);
      set.add(listener);
      return { topic, set, added, listener };
    }));
    const rollBack = (items: (typeof registrations)[number]) => {
      for (const { topic, set, added, listener } of items) if (added) this.removeListener(topic, set, listener);
    };
    this.ensureRunning(options);
    const controller = this.controller;
    try {
      if (this.clientId) {
        if (!await this.sync()) throw new PgBaseError(0, "realtime_connection_changed");
      } else await this.ready;
      if (generation !== this.client.auth.generation || controller?.signal.aborted) throw new PgBaseError(0, "realtime_unsubscribed");
    } catch (error) {
      registrations.forEach(rollBack);
      if (stopWhenEmpty && this.listeners.size === 0 && !this.controller?.signal.aborted) await this.unsubscribe();
      throw error;
    }
    const outcomes = registrations.map((items): SubscriptionOutcome => {
      if (items.some(({ topic, set, listener }) => this.listeners.get(topic) !== set || !set.has(listener))) {
        rollBack(items);
        return { error: new PgBaseError(0, "realtime_unsubscribed") };
      }
      return {
        dispose: async () => {
          if (this.controller !== controller) return;
          for (const { topic, set, listener } of items) this.removeListener(topic, set, listener);
          await this.updateSubscriptions();
        },
      };
    });
    if (outcomes.some((outcome) => "error" in outcome) && this.listeners.size === 0 && !this.controller?.signal.aborted) await this.unsubscribe();
    return outcomes;
  }

  private removeListener(topic: string, set: Set<(event: any) => void>, listener: (event: any) => void): void {
    if (this.listeners.get(topic) !== set) return;
    set.delete(listener);
    if (set.size === 0) this.listeners.delete(topic);
  }

  /**
   * Subscribes to an application-owned topic without exposing its reserved
   * realtime wire name. The callback receives the original UTF-8 topic.
   */
  async subscribeApplication(topic: string, listener: (event: RealtimeCustomEvent) => void): Promise<() => Promise<void>> {
    const wireTopic = applicationWireTopic(topic);
    return this.subscribe(wireTopic, (event) => this.deliver(listener, { topic, data: event.data }, topic));
  }

  async unsubscribe(topic?: string, listener?: (event: any) => void): Promise<void> {
    if (topic === undefined) this.listeners.clear();
    else if (listener === undefined) this.listeners.delete(topic);
    else { const set = this.listeners.get(topic); set?.delete(listener); if (set?.size === 0) this.listeners.delete(topic); }
    await this.updateSubscriptions();
  }

  private async updateSubscriptions(): Promise<void> {
    if (this.listeners.size === 0) {
      this.controller?.abort();
      this.clientId = undefined;
      this.fail(new PgBaseError(0, "realtime_unsubscribed"), "unsubscribed");
      return;
    }
    if (this.clientId) await this.sync();
  }

  private ensureRunning(options: RealtimeSubscriptionOptions): void {
    if (this.running) return;
    // A replay checkpoint belongs to the identity that received it. Token
    // refresh for the same user keeps it; another user or a guest starts fresh.
    const owner = realtimePrincipal(this.client);
    if (this.cursorOwner !== undefined && this.cursorOwner !== owner) this.lastEventId = undefined;
    this.cursorOwner = owner;
    this.maxReconnects = options.maxReconnects ?? 5;
    this.reconnectDelayMs = options.reconnectDelayMs ?? 250;
    this.newReadiness();
    const controller = this.controller = new AbortController();
    const stopOnAuthChange = this.client.auth._onChange(() => { void this.unsubscribe(); });
    this.running = Promise.resolve().then(() => this.run(controller)).finally(() => { stopOnAuthChange(); this.running = undefined; this.ready = undefined; this.resolveReady = undefined; this.rejectReady = undefined; });
  }
  private newReadiness(): void {
    this.readySettled = false;
    this.ready = new Promise<void>((resolve, reject) => { this.resolveReady = resolve; this.rejectReady = reject; });
    // A reconnect can exhaust its budget with nobody awaiting readiness.
    void this.ready.catch(() => {});
  }

  private sync(): Promise<boolean> {
    const controller = this.controller;
    const clientId = this.clientId;
    const result = this.syncing.then(async () => {
      if (controller !== this.controller || controller?.signal.aborted || !clientId || clientId !== this.clientId) return false;
      await this.client._request<void>("/api/realtime", { method: "POST", body: JSON.stringify({ clientId, subscriptions: [...this.listeners.keys()] }) }, controller?.signal);
      return true;
    });
    this.syncing = result.catch(() => {});
    return result;
  }
  private async run(controller: AbortController): Promise<void> {
    if (this.listeners.size === 0) return;
    let reconnects = 0;
    this.notify({ state: "connecting", attempt: 0 });
    while (!controller.signal.aborted && this.listeners.size) {
      let reconnectError: unknown;
      let establishedAt: number | undefined;
      try {
        const response = await this.client._eventStream("/api/realtime", this.lastEventId, controller.signal);
        for await (const message of parseEventStream(response.body!, controller.signal)) {
          if (controller.signal.aborted) return;
          const data = JSON.parse(message.data) as unknown;
          if (message.event === "PB_ERROR") {
            const code = typeof data === "object" && data !== null && "code" in data && typeof data.code === "string" ? data.code : "subscription_failed";
            const error = new PgBaseError(code === "cursor_expired" ? 410 : code === "invalid_cursor" ? 400 : 0, code);
            if (code === "subscription_failed" && typeof data === "object" && data !== null && "retryable" in data && data.retryable === true) throw error;
            return this.fail(error);
          }
          if (message.event === "PB_CONNECT") {
            this.clientId = typeof data === "object" && data !== null && "clientId" in data ? String(data.clientId ?? "") : "";
            if (!this.clientId) throw new PgBaseError(0, "invalid_realtime_connect");
            await this.sync();
            if (controller.signal.aborted) return;
            this.resolveReady?.();
            this.readySettled = true;
            establishedAt = Date.now();
            this.notify({ state: "connected", attempt: reconnects });
            continue;
          }
          if (message.id) this.lastEventId = canonicalDeliveryCursor(message.id);
          const topic = message.event;
          if (!topic) continue;
          const event = topic.startsWith("@")
            ? { topic: topic as `@${string}`, data }
            : recordRealtimeEvent(topic, data);
          if (!event) continue;
          for (const listener of [...(this.listeners.get(topic) ?? [])]) {
            if (controller.signal.aborted) return;
            this.deliver(listener, event, topic);
          }
          if (this.listeners.has(topic)) reconnects = 0;
        }
      } catch (error) {
        if (controller.signal.aborted) return;
        reconnectError = error;
        if (terminalRealtimeError(error)) return this.fail(error);
      }
      if (controller.signal.aborted || this.listeners.size === 0) return;
      this.clientId = undefined;
      if (this.readySettled) this.newReadiness();
      // A quiet session that ran its normal lifetime is not a failed attempt.
      if (establishedAt !== undefined && Date.now() - establishedAt >= healthyStreamMs) reconnects = 0;
      if (reconnects >= this.maxReconnects) return this.fail(reconnectError ?? new PgBaseError(0, "realtime_reconnect_exhausted"), "exhausted");
      reconnects += 1;
      this.notify({ state: "reconnecting", attempt: reconnects, source: "transport", error: reconnectError ?? new PgBaseError(0, "realtime_stream_ended") });
      await waitForReconnect(Math.min(this.reconnectDelayMs * 2 ** (reconnects - 1), 10_000), controller.signal);
    }
  }

  private fail(error: unknown, reason: RealtimeStatus["reason"] = "terminal"): void {
    this.clientId = undefined;
    this.listeners.clear();
    this.controller?.abort();
    if (!this.readySettled) {
      this.rejectReady?.(error);
      this.readySettled = true;
    }
    this.notify({ state: "stopped", attempt: this.currentStatus.attempt, reason, ...(reason === "unsubscribed" ? {} : { error, source: "transport" as const }) });
  }

  private listenerFailure(error: unknown, topic: string): void {
    this.notify({ ...this.currentStatus, error, source: "listener", topic });
  }

  private deliver(listener: (event: any) => unknown, event: unknown, topic: string): void {
    const controller = this.controller;
    const generation = this.client.auth.generation;
    // Listener promises may settle after their transport has stopped or the
    // shared service has connected as another identity.
    const failed = (error: unknown) => {
      if (controller === this.controller && controller && !controller.signal.aborted && generation === this.client.auth.generation) {
        this.listenerFailure(error, topic);
      }
    };
    try { Promise.resolve(listener(event)).catch(failed); }
    catch (error) { failed(error); }
  }

  private notify(status: RealtimeStatus): void {
    this.currentStatus = Object.freeze({ ...status, lastEventId: this.lastEventId });
    const snapshot = this.currentStatus;
    for (const observer of [...this.observers]) {
      if (this.currentStatus !== snapshot) break;
      this.invokeObserver(observer, snapshot);
    }
  }

  private invokeObserver(observer: (status: RealtimeStatus) => void | Promise<void>, status: RealtimeStatus): void {
    try { Promise.resolve(observer(status)).catch(() => {}); }
    catch { /* An observer cannot affect delivery or recursively report itself. */ }
  }
}

type QueuedSubscription = {
  topics: string[];
  listener: (event: any) => void;
  options: RealtimeSubscriptionOptions;
  generation: number;
  resolve: (dispose: () => Promise<void>) => void;
  reject: (error: unknown) => void;
};
type SubscriptionOutcome = { dispose: () => Promise<void> } | { error: unknown };

function settle(request: QueuedSubscription, outcome: SubscriptionOutcome): void {
  if ("dispose" in outcome) request.resolve(outcome.dispose);
  else request.reject(outcome.error);
}

function subscriptionRequestError({ topics, options, generation }: QueuedSubscription, current: number): PgBaseError | undefined {
  if (generation !== current) return new PgBaseError(0, "realtime_unsubscribed");
  if (topics.length === 0 || topics.some((topic) => !validRealtimeTopic(topic))) return new PgBaseError(0, "invalid_realtime_topic");
  if (options.maxReconnects !== undefined && (!Number.isInteger(options.maxReconnects) || options.maxReconnects < 0)) return new PgBaseError(0, "invalid_reconnect_options");
  if (options.reconnectDelayMs !== undefined && (!Number.isFinite(options.reconnectDelayMs) || options.reconnectDelayMs < 0)) return new PgBaseError(0, "invalid_reconnect_options");
  return undefined;
}

/** Identifies the principal a stream runs as; a token without a record identifies itself. */
function realtimePrincipal(client: PgBaseClient): string {
  const { token, record } = client.auth;
  if (!token) return "guest";
  const id = record?.id;
  return typeof id === "string" && id ? `user:${id}` : `token:${token}`;
}

function terminalRealtimeError(error: unknown): boolean {
  return error instanceof PgBaseError &&
    ([400, 401, 403, 410, 413].includes(error.status) || error.code === "cursor_expired");
}

function validRealtimeTopic(topic: string): boolean {
  if (!topic) return false;
  if (!topic.startsWith("@")) return true;
  return new TextEncoder().encode(topic).length >= 2 &&
    new TextEncoder().encode(topic).length <= 256 &&
    !/[\s\x00-\x1f\x7f?#*]/.test(topic);
}

function applicationWireTopic(topic: string): `@app/${string}` {
  const bytes = new TextEncoder().encode(topic);
  if (bytes.length === 0 || bytes.length > 188) throw new PgBaseError(0, "invalid_realtime_topic");
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return `@app/${btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "")}`;
}

function recordRealtimeEvent(topic: string, data: unknown): RealtimeEvent | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const value = data as Record<string, unknown>;
  if (!value.record || !["create", "update", "delete"].includes(value.action as string)) return undefined;
  return { topic, action: value.action as RealtimeEvent["action"], record: value.record as RecordData };
}
