import type { RecordData } from "./types.js";
import { authState, subscribeStorageKey } from "./state-storage.js";
import type { AuthStateStorage, StorageEventSource } from "./state-storage.js";
import { serializeAuthCookie, validateAuthCookieName } from "./auth-cookie.js";
import type { AuthCookieOptions } from "./auth-cookie.js";
export type { AuthCookieOptions } from "./auth-cookie.js";

export interface TokenStorage {
  get(): string | null;
  set(token: string): void;
  clear(): void;
  /** Optional: reports changes another browsing context makes; returns the unsubscribe function. */
  subscribe?(listener: () => void): () => void;
}

export class AuthStore {
  #token: string | null;
  #record: RecordData | null = null;
  #generation = 0;
  #listeners = new Set<(generation: number) => void>();
  #unsubscribe?: () => void;
  /** The token this store last knew to be in storage (null when none). */
  #persisted: string | null = null;

  constructor(private readonly storage?: TokenStorage | AuthStateStorage) {
    const state = storage && "read" in storage ? authState(storage.read()) : null;
    this.#token = storage && "get" in storage ? storage.get() : state?.token ?? null;
    this.#record = state?.record ?? null;
    this.#persisted = this.#token;
    this.#unsubscribe = storage?.subscribe?.(() => this.adoptStored());
  }

  /** Stops following changes other tabs make to the shared storage. */
  dispose(): void {
    this.#unsubscribe?.();
    this.#unsubscribe = undefined;
  }

  get token(): string | null {
    return this.#token;
  }
  get record(): RecordData | null { return this.#record; }
  get isValid(): boolean { return this.#token !== null && this.#token.length > 0; }

  get generation(): number {
    return this.#generation;
  }

  save(token: string, record: RecordData | null = null): void {
    this.#token = token;
    this.#record = record;
    this.#generation += 1;
    try {
      if (this.storage && "write" in this.storage) this.storage.write(authState({ token, record })!);
      else this.storage?.set(token);
      this.#persisted = token;
    } finally { this.notify(); }
  }

  clear(): void {
    const held = this.#token;
    this.#token = null;
    this.#record = null;
    this.#generation += 1;
    try {
      // Shared storage may already hold a newer session another tab saved
      // (refresh tokens are single-use); clearing must not wipe it. A stored
      // token this store held or last knew to be stored is still its own (a
      // cookie-loaded session never reaches storage, and a failed write
      // leaves the previous one), so it is removed.
      const stored = this.storage?.subscribe ? this.storedToken() : undefined;
      const newer = typeof stored === "string" && stored !== held && stored !== this.#persisted;
      if (!newer) {
        this.storage?.clear();
        this.#persisted = null;
      }
    } finally { this.notify(); }
  }

  /** Encodes cached state, not proof of authentication. Set secure for HTTPS. */
  exportToCookie(options: AuthCookieOptions = {}): string {
    return serializeAuthCookie({ token: this.#token, record: this.#record }, options);
  }

  /** Loads untrusted cached state. The server must still validate its token. */
  loadFromCookie(cookie: string, key = "pgbase_auth"): void {
    validateAuthCookieName(key);
    const encoded = cookie.split(";").map((part) => part.trim()).find((part) => part.startsWith(`${key}=`))?.slice(key.length + 1);
    if (encoded === undefined) return;
    try {
      const state = authState(JSON.parse(decodeURIComponent(encoded)));
      if (!state) throw new Error("invalid auth cookie");
      this.#token = state.token;
      this.#record = state.record;
      this.#generation += 1;
      this.notify();
    } catch { this.clear(); }
  }

  /** Adopts state another browsing context wrote, as a new auth generation. */
  private adoptStored(): void {
    let token: string | null;
    let record: RecordData | null;
    try {
      if (this.storage && "read" in this.storage) {
        const state = authState(this.storage.read());
        token = state?.token ?? null;
        record = state?.record ?? null;
      } else {
        token = this.storage?.get() ?? null;
        record = token === this.#token ? this.#record : null;
      }
    } catch { return; }
    this.#persisted = token;
    if (token === this.#token && JSON.stringify(record) === JSON.stringify(this.#record)) return;
    this.#token = token;
    this.#record = record;
    this.#generation += 1;
    this.notify();
  }

  /** The stored token, or undefined when storage cannot be read. */
  private storedToken(): string | null | undefined {
    try {
      if (this.storage && "read" in this.storage) return authState(this.storage.read())?.token ?? null;
      return this.storage?.get() ?? null;
    } catch { return undefined; }
  }

  _onChange(listener: (generation: number) => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  private notify(): void {
    for (const listener of this.#listeners) {
      listener(this.#generation);
    }
  }
}

/**
 * Wrap browser storage only when the caller deliberately supplies it. This
 * keeps token persistence opt-in and makes the storage lifecycle visible at
 * client construction.
 */
export function browserTokenStorage(storage: Storage, key = "pgbase.user.token", events?: StorageEventSource): TokenStorage {
  return {
    get: () => storage.getItem(key),
    set: (token) => storage.setItem(key, token),
    clear: () => storage.removeItem(key),
    subscribe: (listener) => subscribeStorageKey(storage, key, events, listener),
  };
}
