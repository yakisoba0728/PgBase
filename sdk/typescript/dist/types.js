export class PgBaseError extends Error {
    status;
    code;
    details;
    etag;
    retryAfter;
    requestId;
    constructor(status, code, details = {}, etag, retryAfter, 
    /** The server's request ID (error envelope or `X-Request-ID`), for matching the server request log. */
    requestId) {
        super(code);
        this.status = status;
        this.code = code;
        this.details = details;
        this.etag = etag;
        this.retryAfter = retryAfter;
        this.requestId = requestId;
        this.name = "PgBaseError";
    }
}
export class MFAChallengeError extends PgBaseError {
    challenge;
    constructor(status, code, details, challenge, metadata = {}) {
        super(status, code, details, metadata.etag, metadata.retryAfter, metadata.requestId);
        this.challenge = challenge;
        this.name = "MFAChallengeError";
    }
}
