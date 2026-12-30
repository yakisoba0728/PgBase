import type { AuthStore } from "./auth-store.js";
import { PgBaseError, type UserSession } from "./types.js";

export function assertAuthGeneration(auth: AuthStore, generation: number): void {
  if (generation !== auth.generation) throw new PgBaseError(403, "session_changed");
}

/** Check the final auth continuation and account for exactly our own save. */
export function acceptAuthSession<T extends Partial<UserSession>>(auth: AuthStore, generation: number, session: T, adopt: boolean): T {
  assertAuthGeneration(auth, generation);
  if (adopt) {
    const expected = generation + 1;
    try { auth.save(session.token!, session.user); }
    catch (error) { assertAuthGeneration(auth, expected); throw error; }
    // Storage/listeners are caller-owned and may synchronously change auth.
    assertAuthGeneration(auth, expected);
  }
  return session;
}

/** Includes a wrapper's asynchronous mapping, not only its HTTP body read. */
export async function inAuthScope<T>(auth: AuthStore, action: () => Promise<T>): Promise<T> {
  const generation = auth.generation;
  try {
    const result = await action();
    assertAuthGeneration(auth, generation);
    return result;
  } catch (error) {
    assertAuthGeneration(auth, generation);
    throw error;
  }
}
