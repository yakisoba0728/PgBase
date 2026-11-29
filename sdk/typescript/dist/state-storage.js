/**
 * Select browser storage deliberately; the default AuthStore remains
 * memory-only. Stores built on it follow changes other tabs make through
 * the browser's `storage` event; outside a browser that is a no-op.
 */
export function browserAuthStorage(storage, key = "pgbase.user.auth", events) {
    return {
        read: () => {
            const raw = storage.getItem(key);
            if (raw === null)
                return null;
            try {
                return authState(JSON.parse(raw));
            }
            catch {
                return null;
            }
        },
        write: (state) => storage.setItem(key, JSON.stringify(state)),
        clear: () => storage.removeItem(key),
        subscribe: (listener) => subscribeStorageKey(storage, key, events, listener),
    };
}
/** Follows `storage` events for one key of one storage area. */
export function subscribeStorageKey(storage, key, events, listener) {
    const source = events ?? globalThis;
    if (typeof source.addEventListener !== "function" || typeof source.removeEventListener !== "function")
        return () => { };
    const handle = (event) => {
        const change = event;
        // A null key means the whole storage area was cleared.
        if (change.storageArea !== storage || (change.key !== key && change.key !== null))
            return;
        listener();
    };
    source.addEventListener("storage", handle);
    return () => source.removeEventListener("storage", handle);
}
/** Snapshot stored JSON data so callers cannot mutate the restored store through storage. */
export function authState(value) {
    if (!value || typeof value !== "object")
        return null;
    const state = value;
    if (state.token !== null && typeof state.token !== "string")
        return null;
    if (state.record !== null && (typeof state.record !== "object" || Array.isArray(state.record)))
        return null;
    if (!state.token)
        return { token: null, record: null };
    return JSON.parse(JSON.stringify({ token: state.token, record: state.record ?? null }));
}
