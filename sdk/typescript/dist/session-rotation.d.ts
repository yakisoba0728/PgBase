import type { PgBaseClient } from "./index.js";
import { type UserSession } from "./types.js";
/** Public and named realms share one queue per client. */
export declare class SessionRotation {
    private readonly client;
    private pendingRefresh?;
    private pendingLogout?;
    private rotation?;
    constructor(client: PgBaseClient);
    private origin;
    refresh(path: string, signal?: AbortSignal): Promise<UserSession>;
    logout(path: string, signal?: AbortSignal): Promise<void>;
}
