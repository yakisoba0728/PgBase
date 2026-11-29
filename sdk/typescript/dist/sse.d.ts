import type { RecordEvent } from "./types.js";
export declare function canonicalDeliveryCursor(value: string | number): string;
/**
 * A stream that stayed established at least this long ended normally (the
 * server closes every stream after its 30-minute lifetime), so its close does
 * not consume the reconnect budget. A server that keeps accepting and
 * dropping connections still exhausts it.
 */
export declare const healthyStreamMs = 30000;
export type SSEMessage = {
    event?: string;
    id?: string;
    data: string;
};
export declare function parseEventStream(body: ReadableStream<Uint8Array>, signal?: AbortSignal): AsyncGenerator<SSEMessage>;
export declare function parseSSEMessage(raw: string): SSEMessage | undefined;
export declare function deliveryCursor(message: SSEMessage): string | undefined;
export declare function recordEvent(message: SSEMessage, deliveryId: string): RecordEvent | undefined;
export declare function waitForReconnect(delay: number, signal?: AbortSignal): Promise<void>;
