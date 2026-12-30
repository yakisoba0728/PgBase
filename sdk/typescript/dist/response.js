/** Read errors remain transport errors; only invalid JSON uses the supplied fallback. */
export async function responseJSON(response, invalid) {
    const text = await response.text();
    if (response.status === 204)
        return undefined;
    try {
        return JSON.parse(text);
    }
    catch {
        return invalid();
    }
}
/** The server may report the request ID in the error envelope or only in the header. */
export function errorDetails(response, body) {
    const error = body?.error;
    return {
        code: error?.code ?? "request_failed",
        details: error?.details ?? {},
        requestId: typeof error?.requestId === "string" && error.requestId
            ? error.requestId
            : response.headers.get("X-Request-ID") ?? undefined,
        retryAfter: response.headers.get("Retry-After") ?? undefined,
    };
}
