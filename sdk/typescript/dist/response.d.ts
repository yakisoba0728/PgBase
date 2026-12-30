/** Read errors remain transport errors; only invalid JSON uses the supplied fallback. */
export declare function responseJSON(response: Response, invalid: () => unknown): Promise<unknown>;
/** The server may report the request ID in the error envelope or only in the header. */
export declare function errorDetails(response: Response, body: unknown): {
    code: string;
    details: Record<string, string[]>;
    requestId: string | undefined;
    retryAfter: string | undefined;
};
