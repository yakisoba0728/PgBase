import type { RecordData } from "./types.js";
export type AuthState = {
    token: string | null;
    record: RecordData | null;
};
/** Opt-in synchronous storage for a complete auth state, separate from token-only storage. */
export interface AuthStateStorage {
    read(): AuthState | null;
    write(state: AuthState): void;
    clear(): void;
    /**
     * Optional: calls `listener` when another browsing context (tab, window)
     * changes the stored state, so an `AuthStore` can adopt it. Returns the
     * unsubscribe function.
     */
    subscribe?(listener: () => void): () => void;
}
/** Where `storage` events arrive; `globalThis` (the window) by default. */
export type StorageEventSource = Pick<EventTarget, "addEventListener" | "removeEventListener">;
/**
 * Select browser storage deliberately; the default AuthStore remains
 * memory-only. Stores built on it follow changes other tabs make through
 * the browser's `storage` event; outside a browser that is a no-op.
 */
export declare function browserAuthStorage(storage: Storage, key?: string, events?: StorageEventSource): AuthStateStorage;
/** Follows `storage` events for one key of one storage area. */
export declare function subscribeStorageKey(storage: Storage, key: string, events: StorageEventSource | undefined, listener: () => void): () => void;
/** Snapshot stored JSON data so callers cannot mutate the restored store through storage. */
export declare function authState(value: unknown): AuthState | null;
