import type { RecordData } from "./types.js";
import type { AuthStateStorage, StorageEventSource } from "./state-storage.js";
import type { AuthCookieOptions } from "./auth-cookie.js";
export type { AuthCookieOptions } from "./auth-cookie.js";
export interface TokenStorage {
    get(): string | null;
    set(token: string): void;
    clear(): void;
    /** Optional: reports changes another browsing context makes; returns the unsubscribe function. */
    subscribe?(listener: () => void): () => void;
}
export declare class AuthStore {
    #private;
    private readonly storage?;
    constructor(storage?: TokenStorage | AuthStateStorage | undefined);
    /** Stops following changes other tabs make to the shared storage. */
    dispose(): void;
    get token(): string | null;
    get record(): RecordData | null;
    get isValid(): boolean;
    get generation(): number;
    save(token: string, record?: RecordData | null): void;
    clear(): void;
    /** Encodes cached state, not proof of authentication. Set secure for HTTPS. */
    exportToCookie(options?: AuthCookieOptions): string;
    /** Loads untrusted cached state. The server must still validate its token. */
    loadFromCookie(cookie: string, key?: string): void;
    /** Adopts state another browsing context wrote, as a new auth generation. */
    private adoptStored;
    /** The stored token, or undefined when storage cannot be read. */
    private storedToken;
    _onChange(listener: (generation: number) => void): () => void;
    private notify;
}
/**
 * Wrap browser storage only when the caller deliberately supplies it. This
 * keeps token persistence opt-in and makes the storage lifecycle visible at
 * client construction.
 */
export declare function browserTokenStorage(storage: Storage, key?: string, events?: StorageEventSource): TokenStorage;
