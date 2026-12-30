import type { AuthStore } from "./auth-store.js";
import { type UserSession } from "./types.js";
export declare function assertAuthGeneration(auth: AuthStore, generation: number): void;
/** Check the final auth continuation and account for exactly our own save. */
export declare function acceptAuthSession<T extends Partial<UserSession>>(auth: AuthStore, generation: number, session: T, adopt: boolean): T;
/** Includes a wrapper's asynchronous mapping, not only its HTTP body read. */
export declare function inAuthScope<T>(auth: AuthStore, action: () => Promise<T>): Promise<T>;
