import { PgBaseError } from "./types.js";
import type { RecordEvent } from "./types.js";

export function canonicalDeliveryCursor(value: string | number): string {
  if (typeof value === "number" && !Number.isSafeInteger(value)) throw new PgBaseError(0, "invalid_cursor");
  const text = String(value);
  if (!/^\d+$/.test(text)) throw new PgBaseError(0, "invalid_cursor");
  const cursor = BigInt(text);
  if (cursor > 9_223_372_036_854_775_807n) throw new PgBaseError(0, "invalid_cursor");
  return cursor.toString();
}

/**
 * A stream that stayed established at least this long ended normally (the
 * server closes every stream after its 30-minute lifetime), so its close does
 * not consume the reconnect budget. A server that keeps accepting and
 * dropping connections still exhausts it.
 */
export const healthyStreamMs = 30_000;

export type SSEMessage = { event?: string; id?: string; data: string };

export async function* parseEventStream(
  body: ReadableStream<Uint8Array>,
  signal?: AbortSignal,
): AsyncGenerator<SSEMessage> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffered = "";
  try {
    while (!signal?.aborted) {
      const { done, value } = await reader.read();
      buffered += decoder.decode(value, { stream: !done });
      const messages = buffered.split(/\r?\n\r?\n/);
      buffered = messages.pop() ?? "";
      for (const raw of messages) {
        const message = parseSSEMessage(raw);
        if (message) {
          yield message;
        }
      }
      if (done) {
        break;
      }
    }
  } finally {
    // A consumer may stop on a malformed frame while the server is still
    // streaming. Releasing the lock alone leaves that HTTP response alive.
    try { await reader.cancel(); } catch { /* Preserve the consumer/transport error. */ }
    reader.releaseLock();
  }
}

export function parseSSEMessage(raw: string): SSEMessage | undefined {
  const message: SSEMessage = { data: "" };
  for (const line of raw.split(/\r?\n/)) {
    if (line.startsWith("event:")) {
      message.event = line.slice(6).replace(/^ /, "");
    } else if (line.startsWith("id:")) {
      message.id = line.slice(3).replace(/^ /, "");
    } else if (line.startsWith("data:")) {
      message.data += `${message.data ? "\n" : ""}${line.slice(5).trimStart()}`;
    }
  }
  return message.data ? message : undefined;
}

export function deliveryCursor(message: SSEMessage): string | undefined {
  if (!message.id || !/^\d+$/.test(message.id)) {
    return undefined;
  }
  try {
    const cursor = BigInt(message.id);
    return cursor <= 9_223_372_036_854_775_807n ? cursor.toString() : undefined;
  } catch {
    return undefined;
  }
}

export function recordEvent(message: SSEMessage, deliveryId: string): RecordEvent | undefined {
  if (message.event !== "record") {
    return undefined;
  }
  try {
    const value = JSON.parse(message.data) as Omit<RecordEvent, "deliveryId">;
    if (!value.eventId || typeof value.eventId !== "string") {
      return undefined;
    }
    return { ...value, deliveryId };
  } catch {
    return undefined;
  }
}

export function waitForReconnect(delay: number, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) return Promise.resolve();
  return new Promise((resolve) => {
    const finish = () => {
      clearTimeout(timer);
      signal?.removeEventListener("abort", finish);
      resolve();
    };
    const timer = setTimeout(finish, delay);
    signal?.addEventListener("abort", finish, { once: true });
  });
}
