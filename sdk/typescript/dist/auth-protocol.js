import { acceptAuthSession, inAuthScope } from "./auth-scope.js";
import { requestOptions, withFields, withRecordOptions } from "./request-options.js";
import { MFAChallengeError, PgBaseError } from "./types.js";
/** Turns an `mfa_required` failure into a typed challenge, keeping its response metadata. */
function mfaChallenge(error) {
    if (!(error instanceof PgBaseError) || error.code !== "mfa_required" || error instanceof MFAChallengeError)
        return error;
    const [challengeToken] = error.details.challengeToken ?? [];
    const [expiresAt] = error.details.expiresAt ?? [];
    if (!challengeToken || !expiresAt)
        return error;
    return new MFAChallengeError(error.status, error.code, error.details, { challengeToken, expiresAt }, error);
}
function authPath(action, realm) {
    const prefix = realm === undefined ? "" : `${encodeURIComponent(realm)}/`;
    return `/api/v1/auth/${prefix}${action}`;
}
export function passwordSession(client, action, email, password, options, signal, realm) {
    const [query, requestSignal] = requestOptions(options, signal);
    const body = {
        email, password,
        ...(action === "register" && query?.profile !== undefined ? { fields: query.profile } : {}),
    };
    return postSession(client, authPath(action, realm), body, {
        allowTokenOnly: true, mfa: action === "login" || realm !== undefined,
    }, query, requestSignal);
}
// Projected completions can lack a user. Only endpoints that previously
// accepted a token alone may install that kind of session.
export async function postSession(client, path, body, policy, options, signal) {
    const [query, requestSignal] = requestOptions(options, signal);
    const generation = client.auth.generation;
    try {
        const session = await client._request(withFields(path, query), {
            method: "POST", body: JSON.stringify(body),
        }, requestSignal, query?.requestKey);
        const adopt = !!session.token && (!!session.user || !!policy.allowTokenOnly);
        return acceptAuthSession(client.auth, generation, session, adopt);
    }
    catch (error) {
        throw policy.mfa ? mfaChallenge(error) : error;
    }
}
export class AuthRealm {
    client;
    name;
    constructor(client, name) {
        this.client = client;
        this.name = name;
    }
    path(action) { return authPath(action, this.name); }
    register(email, password, options, signal) {
        return passwordSession(this.client, "register", email, password, options, signal, this.name);
    }
    login(email, password, options, signal) {
        return passwordSession(this.client, "login", email, password, options, signal, this.name);
    }
    /** Returns the sign-in methods enabled for this auth collection. */
    methods(signal) {
        return inAuthScope(this.client.auth, async () => {
            const methods = await this.client._request(this.path("methods"), {}, signal);
            return { ...methods, oauth2: methods.oauth2 ?? { enabled: false, providers: [] } };
        });
    }
    /** Rotates the current bearer token after validating its replacement session. */
    refresh(signal) { return this.client._refresh(this.path("refresh"), signal); }
    session(signal) { return this.client._request(this.path("session"), {}, signal); }
    logout(signal) { return this.client._logout(this.path("logout"), signal); }
    requestPasswordReset(email, signal) { return this.client._request(this.path("request-password-reset"), { method: "POST", body: JSON.stringify({ email }) }, signal); }
    requestOTP(email, signal) { return this.client._request(this.path("otp/request"), { method: "POST", body: JSON.stringify({ email }) }, signal); }
    completeOTP(otpId, code, signal) {
        return postSession(this.client, this.path("otp/complete"), { otpId, code }, { allowTokenOnly: true, mfa: true }, signal);
    }
    profile(options, signal) {
        const [query, requestSignal] = requestOptions(options, signal);
        return this.profileAttributes(withRecordOptions(this.path("profile"), query), () => ({}), requestSignal, query?.requestKey);
    }
    updateProfile(profile, options, signal) {
        const [query, requestSignal] = requestOptions(options, signal);
        return this.profileAttributes(withFields(this.path("profile"), query), () => ({
            method: "PATCH", body: JSON.stringify(profile),
        }), requestSignal, query?.requestKey);
    }
    profileAttributes(path, init, signal, requestKey) {
        return inAuthScope(this.client.auth, async () => {
            const response = await this.client._request(path, init(), signal, requestKey);
            return response.attributes;
        });
    }
    oauthStart(provider, redirectUri, options, signal) {
        const [start, requestSignal] = oauthStartArguments(options, signal);
        return this.client._request(this.path("oauth/start"), {
            method: "POST", body: JSON.stringify({ provider, redirectUri, ...start }),
        }, requestSignal);
    }
    /** Starts OAuth and delegates browser/popup/deep-link navigation to the host. */
    async oauthStartAndOpen(provider, redirectUri, options, signal) {
        const started = await this.oauthStart(provider, redirectUri, { requireCodeVerifier: options.requireCodeVerifier }, signal);
        await options.open(started.authorizationUrl);
        return started;
    }
    async oauthWithBrowser(provider, redirectUri, adapter, options, signal) {
        const [query, requestSignal] = requestOptions(options, signal);
        try {
            // The verifier never leaves this call, so a leaked callback URL cannot complete the flow.
            const started = await this.oauthStart(provider, redirectUri, { requireCodeVerifier: true }, requestSignal);
            const expectedState = new URL(started.authorizationUrl).searchParams.get("state");
            if (!expectedState)
                throw new OAuthCallbackError("invalid_start", "The OAuth start URL is missing state.");
            await adapter.open(started.authorizationUrl);
            const callback = await callbackWithAbort(adapter, requestSignal);
            if (callback.origin !== new URL(redirectUri).origin)
                throw new OAuthCallbackError("invalid_callback_origin", "The OAuth callback origin does not match the redirect URL.");
            const { state, code } = callbackParameters(callback);
            if (state !== expectedState)
                throw new OAuthCallbackError("invalid_state", "The OAuth callback state does not match the OAuth start state.");
            return await this.oauthComplete(provider, state, code, { ...query, codeVerifier: started.codeVerifier }, requestSignal);
        }
        finally {
            adapter.close?.();
        }
    }
    oauthLink(currentPassword, provider, redirectUri, options, signal) {
        const [start, requestSignal] = oauthStartArguments(options, signal);
        return this.client._request("/api/v1/auth/oauth/link", {
            method: "POST", body: JSON.stringify({ currentPassword, provider, redirectUri, ...start }),
        }, requestSignal);
    }
    /** Removes the signed-in user's link to an OAuth provider. */
    oauthUnlink(provider, signal) { return this.client._request(`/api/v1/auth/oauth/providers/${encodeURIComponent(provider)}`, { method: "DELETE" }, signal); }
    /** The signed-in user's stored OAuth avatar; show it with `URL.createObjectURL`. */
    avatar(signal) { return this.client._blob("/api/v1/auth/avatar", {}, signal); }
    oauthComplete(provider, state, code, options, signal) {
        const [query, requestSignal] = requestOptions(options, signal);
        return postSession(this.client, "/api/v1/auth/oauth/complete", {
            provider, state, code,
            ...(query?.codeVerifier === undefined ? {} : { codeVerifier: query.codeVerifier }),
            ...(query?.profile === undefined ? {} : { fields: query.profile }),
        }, {}, query, requestSignal);
    }
    oauthCompleteFromURL(provider, callbackURL, options, signal) {
        const url = typeof callbackURL === "string" ? new URL(callbackURL) : callbackURL;
        const { state, code } = callbackParameters(url);
        return this.oauthComplete(provider, state, code, options, signal);
    }
}
function callbackParameters(url) {
    const providerError = url.searchParams.get("error");
    if (providerError)
        throw new OAuthCallbackError(providerError, url.searchParams.get("error_description") ?? undefined);
    const state = url.searchParams.get("state");
    const code = url.searchParams.get("code");
    if (!state || !code)
        throw new OAuthCallbackError("invalid_callback", "The OAuth callback is missing state or code.");
    return { state, code };
}
async function callbackWithAbort(adapter, signal) {
    if (signal?.aborted)
        throw new DOMException("aborted", "AbortError");
    const callback = adapter.waitForCallback(signal).then((value) => typeof value === "string" ? new URL(value) : value);
    if (!signal)
        return callback;
    let abort;
    try {
        return await Promise.race([callback, new Promise((_, reject) => {
                abort = () => reject(new DOMException("aborted", "AbortError"));
                signal.addEventListener("abort", abort, { once: true });
                if (signal.aborted)
                    abort();
            })]);
    }
    finally {
        signal.removeEventListener("abort", abort);
    }
}
export class OAuthCallbackError extends Error {
    code;
    constructor(code, message) {
        super(message ?? code);
        this.code = code;
        this.name = "OAuthCallbackError";
    }
}
function oauthStartArguments(optionsOrSignal, signal) {
    if (optionsOrSignal && "aborted" in optionsOrSignal)
        return [{}, optionsOrSignal];
    // Servers before the opt-in reject unknown keys, so the key is sent only when requested.
    return [optionsOrSignal?.requireCodeVerifier ? { requireCodeVerifier: true } : {}, signal];
}
