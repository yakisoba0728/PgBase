import type { PgBaseClient } from "./index.js";
import type { AuthCreationOptions, AuthMethods, OAuthBrowserAdapter, OAuthCompleteOptions, OAuthLaunchOptions, OAuthStart, OAuthStartOptions, RecordData, RecordGetOptions, RecordWriteOptions, UserSession } from "./types.js";
export declare function passwordSession(client: PgBaseClient, action: "register" | "login", email: string, password: string, options?: AuthCreationOptions | AbortSignal, signal?: AbortSignal, realm?: string): Promise<UserSession>;
export declare function postSession(client: PgBaseClient, path: string, body: object, policy: {
    allowTokenOnly?: boolean;
    mfa?: boolean;
}, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
export declare class AuthRealm {
    private readonly client;
    readonly name: string;
    constructor(client: PgBaseClient, name: string);
    private path;
    register<T extends RecordData = RecordData>(email: string, password: string, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    login(email: string, password: string, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    /** Returns the sign-in methods enabled for this auth collection. */
    methods(signal?: AbortSignal): Promise<AuthMethods>;
    /** Rotates the current bearer token after validating its replacement session. */
    refresh(signal?: AbortSignal): Promise<UserSession>;
    session(signal?: AbortSignal): Promise<UserSession>;
    logout(signal?: AbortSignal): Promise<void>;
    requestPasswordReset(email: string, signal?: AbortSignal): Promise<void>;
    requestOTP(email: string, signal?: AbortSignal): Promise<{
        otpId: string;
        expiresAt: string;
    }>;
    completeOTP(otpId: string, code: string, signal?: AbortSignal): Promise<UserSession>;
    profile<T extends RecordData = RecordData>(options?: RecordGetOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    updateProfile<T extends RecordData = RecordData>(profile: T, options?: RecordWriteOptions | AbortSignal, signal?: AbortSignal): Promise<T>;
    private profileAttributes;
    oauthStart(provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart>;
    /** Starts OAuth and delegates browser/popup/deep-link navigation to the host. */
    oauthStartAndOpen(provider: string, redirectUri: string, options: OAuthLaunchOptions & OAuthStartOptions, signal?: AbortSignal): Promise<OAuthStart>;
    oauthWithBrowser<T extends RecordData = RecordData>(provider: string, redirectUri: string, adapter: OAuthBrowserAdapter, options?: AuthCreationOptions<T> | AbortSignal, signal?: AbortSignal): Promise<UserSession>;
    oauthLink(currentPassword: string, provider: string, redirectUri: string, options?: OAuthStartOptions | AbortSignal, signal?: AbortSignal): Promise<OAuthStart>;
    /** Removes the signed-in user's link to an OAuth provider. */
    oauthUnlink(provider: string, signal?: AbortSignal): Promise<void>;
    /** The signed-in user's stored OAuth avatar; show it with `URL.createObjectURL`. */
    avatar(signal?: AbortSignal): Promise<Blob>;
    oauthComplete<T extends RecordData = RecordData>(provider: string, state: string, code: string, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
    oauthCompleteFromURL<T extends RecordData = RecordData>(provider: string, callbackURL: string | URL, options?: OAuthCompleteOptions<T> | AbortSignal, signal?: AbortSignal): Promise<Partial<UserSession>>;
}
export declare class OAuthCallbackError extends Error {
    readonly code: string;
    constructor(code: string, message?: string);
}
