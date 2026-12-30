import { acceptAuthSession, assertAuthGeneration } from "./auth-scope.js";
import { PgBaseError } from "./types.js";
/** Public and named realms share one queue per client. */
export class SessionRotation {
    client;
    pendingRefresh;
    pendingLogout;
    rotation;
    constructor(client) {
        this.client = client;
    }
    // A refresh preserves the original session's identity. Explicit changes
    // begin a new chain and invalidate queued work from an earlier login.
    origin() {
        const generation = this.client.auth.generation;
        return this.rotation?.generation === generation ? this.rotation.origin : generation;
    }
    refresh(path, signal) {
        const origin = this.origin();
        const previous = this.pendingRefresh;
        const logout = this.pendingLogout;
        const operation = (async () => {
            if (logout)
                await logout.catch(() => { });
            if (previous)
                await previous.catch(() => { });
            // Earlier queued rotations may replace our token, but an explicit login
            // or logout must not let old work act on another session.
            if (this.origin() !== origin) {
                throw new PgBaseError(403, "session_changed");
            }
            if (!this.client.auth.token)
                throw new PgBaseError(0, "authentication_required");
            const generation = this.client.auth.generation;
            const session = refreshSession(await this.client._request(path, { method: "POST" }, signal));
            assertAuthGeneration(this.client.auth, generation);
            this.rotation = { generation: generation + 1, origin };
            return acceptAuthSession(this.client.auth, generation, session, true);
        })();
        this.pendingRefresh = operation;
        const clear = () => { if (this.pendingRefresh === operation)
            this.pendingRefresh = undefined; };
        void operation.then(clear, clear);
        return operation;
    }
    logout(path, signal) {
        const origin = this.origin();
        const refresh = this.pendingRefresh;
        const operation = (async () => {
            if (refresh)
                await refresh.catch(() => { });
            if (this.origin() !== origin)
                return;
            const current = this.client.auth.generation;
            try {
                await this.client._request(path, { method: "POST" }, signal);
            }
            finally {
                if (current === this.client.auth.generation)
                    this.client.auth.clear();
            }
        })();
        this.pendingLogout = operation;
        const clear = () => { if (this.pendingLogout === operation)
            this.pendingLogout = undefined; };
        void operation.then(clear, clear);
        return operation;
    }
}
/** Refresh responses always contain a replacement token, unlike session reads. */
function refreshSession(value) {
    if (!value || typeof value !== "object")
        throw new PgBaseError(0, "invalid_session_response");
    const session = value;
    const user = session.user;
    if (typeof session.token !== "string" || session.token.length === 0 || typeof session.expiresAt !== "string" || !user || typeof user !== "object") {
        throw new PgBaseError(0, "invalid_session_response");
    }
    const details = user;
    if (typeof details.id !== "string" || typeof details.email !== "string" || typeof details.createdAt !== "string") {
        throw new PgBaseError(0, "invalid_session_response");
    }
    if (details.verified !== undefined && typeof details.verified !== "boolean")
        throw new PgBaseError(0, "invalid_session_response");
    if (details.authCollection !== undefined && typeof details.authCollection !== "string")
        throw new PgBaseError(0, "invalid_session_response");
    if (details.authCollectionId !== undefined && typeof details.authCollectionId !== "string")
        throw new PgBaseError(0, "invalid_session_response");
    return { token: session.token, expiresAt: session.expiresAt, user: details };
}
