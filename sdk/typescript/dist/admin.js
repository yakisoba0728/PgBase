import { responseJSON } from "./response.js";
export class AdminAPIError extends Error {
    status;
    code;
    details;
    retryAfter;
    requestId;
    /** `requestId` is the server's request ID (error envelope or `X-Request-ID`), for matching the server request log. */
    constructor(status, code, details = {}, retryAfter, requestId) {
        super(code);
        this.status = status;
        this.code = code;
        this.details = details;
        this.retryAfter = retryAfter;
        this.requestId = requestId;
        this.name = "AdminAPIError";
    }
}
/** The preview binds the exact request body and replay identity. Inspect the
 * copy returned by preview; editing it cannot change what apply submits. */
export class ApprovedSchemaPlan {
    #body;
    #preview;
    #operationID = crypto.randomUUID();
    #idempotencyKey = crypto.randomUUID();
    constructor(change, plan) {
        this.#body = JSON.stringify({ ...change, checksum: plan.checksum, baseVersion: plan.baseVersion });
        this.#preview = JSON.stringify(plan);
    }
    get preview() { return JSON.parse(this.#preview); }
    get operationID() { return this.#operationID; }
    request() {
        return { body: this.#body, headers: { "PgBase-Operation-ID": this.#operationID, "Idempotency-Key": this.#idempotencyKey } };
    }
}
/** A preview plus its exact approved JSON document. The apply body keeps this
 * private snapshot so hooks and large JSON integers survive preview. */
export class ApprovedSchemaImportPlan {
    baseVersion;
    checksum;
    policyChecksum;
    changes;
    document;
    operationId = crypto.randomUUID();
    idempotencyKey = crypto.randomUUID();
    #applyBody;
    constructor(preview, documentJSON) {
        this.baseVersion = preview.baseVersion;
        this.checksum = preview.checksum;
        this.policyChecksum = preview.policyChecksum;
        this.changes = preview.changes;
        this.document = preview.document;
        this.#applyBody = `{"document":${documentJSON},"baseVersion":${JSON.stringify(preview.baseVersion)},"checksum":${JSON.stringify(preview.checksum)}}`;
    }
    request() {
        return { body: this.#applyBody, headers: { "PgBase-Operation-ID": this.operationId, "Idempotency-Key": this.idempotencyKey } };
    }
}
/** Browser administrator client. Cookies are managed by the browser and CSRF
 * tokens stay in memory. Use a same-origin URL; a public user token is a
 * separate identity and is never attached to administrator requests. */
export class PgBaseAdminClient {
    baseURL;
    #csrf = "";
    #generation = 0;
    #transition = 0;
    #pendingAuth;
    #fetch;
    constructor(baseURL, options = {}) {
        this.baseURL = baseURL;
        this.#fetch = options.fetch ?? globalThis.fetch.bind(globalThis);
    }
    login(email, password, options) {
        const { otpCode, signal } = options && "aborted" in options ? { signal: options, otpCode: undefined } : options ?? {};
        return this.transitionAuth(() => this.adopt("/api/admin/auth/login", { method: "POST", body: JSON.stringify({ email, password, otpCode }) }, signal));
    }
    resume(signal) {
        return this.transitionAuth(() => this.adopt("/api/admin/session", {}, signal));
    }
    logout(signal) {
        return this.transitionAuth(async () => {
            const generation = this.#generation;
            await this.request("/api/admin/auth/logout", { method: "POST" }, signal);
            if (generation === this.#generation) {
                this.#csrf = "";
                this.#generation++;
            }
        });
    }
    transitionAuth(apply) {
        // The browser applies Set-Cookie before fetch resolves. Keep the cookie and
        // CSRF update together even when a later operation supersedes this result.
        const transition = ++this.#transition;
        const run = async () => {
            try {
                const result = await apply();
                if (transition === this.#transition)
                    return result;
            }
            catch (error) {
                if (transition === this.#transition)
                    throw error;
            }
            throw new AdminAPIError(403, "session_changed");
        };
        const operation = this.#pendingAuth ? this.#pendingAuth.then(run, run) : run();
        this.#pendingAuth = operation;
        const clear = () => { if (this.#pendingAuth === operation)
            this.#pendingAuth = undefined; };
        void operation.then(clear, clear);
        return operation;
    }
    catalog(signal) { return this.request("/api/admin/collections", {}, signal); }
    generateAppleClientSecret(input, signal) {
        return this.request("/api/admin/settings/apple/generate-client-secret", { method: "POST", body: JSON.stringify(input) }, signal);
    }
    scaffolds(signal) { return this.request("/api/admin/collections/scaffolds", {}, signal); }
    truncateCollection(name, signal) {
        return this.request(`/api/admin/collections/${encodeURIComponent(name)}/truncate`, { method: "POST", body: JSON.stringify({ name }) }, signal);
    }
    async plan(change, signal) {
        // Snapshot before awaiting: caller edits while the preview runs must not
        // bind a different change to the server's returned checksum.
        const body = JSON.stringify(change);
        const plan = await this.request("/api/admin/collections/plan", { method: "POST", body }, signal);
        return new ApprovedSchemaPlan(JSON.parse(body), plan);
    }
    apply(plan, signal) {
        return this.request("/api/admin/collections/apply", { method: "POST", ...plan.request() }, signal);
    }
    operation(id, signal) { return this.request(`/api/admin/schema-operations/${encodeURIComponent(id)}`, {}, signal); }
    exportSchema(signal) { return this.request("/api/admin/schema/export", {}, signal); }
    exportSchemaJSON(signal) { return this.requestText("/api/admin/schema/export", {}, signal); }
    /** Record and profile type declarations for the live schema, as `pgbase schema types` writes them. */
    schemaTypes(language = "ts", signal) { return this.requestText(`/api/admin/schema/types?lang=${language}`, {}, signal); }
    async previewSchemaImport(document, signal) {
        return this.previewSchemaImportJSON(JSON.stringify(document), signal);
    }
    async previewSchemaImportJSON(documentJSON, signal) {
        const raw = await this.requestText("/api/admin/schema/import/preview", { method: "POST", body: documentJSON }, signal);
        let preview;
        try {
            preview = JSON.parse(raw);
        }
        catch {
            throw new AdminAPIError(0, "invalid_json_response");
        }
        return new ApprovedSchemaImportPlan(preview, approvedDocumentJSON(raw));
    }
    applySchemaImport(plan, signal) {
        const request = plan instanceof ApprovedSchemaImportPlan ? plan.request() : { headers: { "PgBase-Operation-ID": plan.operationId ?? "", "Idempotency-Key": plan.idempotencyKey ?? "" }, body: JSON.stringify({ document: plan.document, baseVersion: plan.baseVersion, checksum: plan.checksum }) };
        return this.request("/api/admin/schema/import/apply", { method: "POST", ...request }, signal);
    }
    schemaImportOperation(id, signal) {
        return this.request(`/api/admin/schema/import/operations/${encodeURIComponent(id)}`, {}, signal);
    }
    logs(options = {}, signal) {
        const query = new URLSearchParams();
        if (options.before !== undefined)
            query.set("before", String(options.before));
        if (options.statusClass !== undefined)
            query.set("statusClass", String(options.statusClass));
        return this.request(`/api/admin/logs?${query}`, {}, signal);
    }
    jobs(signal) { return this.request("/api/admin/jobs", {}, signal); }
    configureJob(id, schedule, enabled, signal, timezone) { return this.request(`/api/admin/jobs/${encodeURIComponent(id)}`, { method: "PUT", body: JSON.stringify({ schedule, enabled, ...(timezone === undefined ? {} : { timezone }) }) }, signal); }
    queueJob(id, signal) { return this.request(`/api/admin/jobs/${encodeURIComponent(id)}/run`, { method: "POST" }, signal); }
    /**
     * One job's runs, newest first; pass the previous page's `nextCursor` as
     * `cursor`. The route is absent (404) when the process runs no job worker.
     */
    jobRuns(id, options = {}, signal) {
        const query = new URLSearchParams();
        if (options.limit !== undefined)
            query.set("limit", String(options.limit));
        if (options.cursor !== undefined)
            query.set("cursor", options.cursor);
        return this.request(`/api/admin/jobs/${encodeURIComponent(id)}/runs${query.size ? `?${query}` : ""}`, {}, signal);
    }
    fileStorageSettings(signal) { return this.request("/api/admin/storage/files", {}, signal); }
    updateFileStorage(input, signal) { return this.request("/api/admin/storage/files", { method: "PUT", body: JSON.stringify(input) }, signal); }
    async testFileStorage(signal) { await this.request("/api/admin/storage/files/test", { method: "POST" }, signal); }
    backupStorageSettings(signal) { return this.request("/api/admin/storage/backups", {}, signal); }
    updateBackupStorage(input, signal) { return this.request("/api/admin/storage/backups", { method: "PUT", body: JSON.stringify(input) }, signal); }
    async testBackupStorage(signal) { await this.request("/api/admin/storage/backups/test", { method: "POST" }, signal); }
    administratorAccounts(options = {}, signal) {
        const query = new URLSearchParams();
        if (options.limit !== undefined)
            query.set("limit", String(options.limit));
        if (options.after !== undefined)
            query.set("after", options.after);
        const suffix = query.size === 0 ? "" : `?${query}`;
        return this.request(`/api/admin/administrators${suffix}`, {}, signal);
    }
    /** Requires the acting administrator's current password (403 `current_password_invalid` otherwise), like the other administrator-security changes. */
    createAdministrator(email, password, currentPassword, signal) {
        return this.request("/api/admin/administrators", { method: "POST", body: JSON.stringify({ currentPassword, email, password }) }, signal);
    }
    setAdministratorActive(id, active, currentPassword, signal) {
        return this.request(`/api/admin/administrators/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify({ currentPassword, active }) }, signal);
    }
    /** Replaces another administrator's password; the server refuses your own ID (409), which needs PATCH /api/admin/profile with the current password. */
    async setAdministratorPassword(id, newPassword, currentPassword, signal) {
        await this.request(`/api/admin/administrators/${encodeURIComponent(id)}/password-reset`, { method: "POST", body: JSON.stringify({ currentPassword, newPassword }) }, signal);
    }
    async revokeAdministratorSessions(id, signal) {
        await this.request(`/api/admin/administrators/${encodeURIComponent(id)}/revoke-sessions`, { method: "POST", body: "{}" }, signal);
    }
    backups(signal) { return this.request("/api/admin/backups", {}, signal); }
    createBackup(signal) { return this.request("/api/admin/backups", { method: "POST" }, signal); }
    uploadBackup(archive, signal) {
        return this.request("/api/admin/backups/upload", { method: "POST", body: archive, headers: { "Content-Type": "application/gzip" } }, signal);
    }
    downloadBackup(id, signal) {
        return this.requestBlob(`/api/admin/backups/${encodeURIComponent(id)}`, {}, signal);
    }
    async deleteBackup(id, signal) {
        await this.request(`/api/admin/backups/${encodeURIComponent(id)}`, { method: "DELETE" }, signal);
    }
    restoreBackup(id, signal) {
        return this.request(`/api/admin/backups/${encodeURIComponent(id)}/restore`, { method: "POST" }, signal);
    }
    backupJob(id, signal) {
        return this.request(`/api/admin/backup-jobs/${encodeURIComponent(id)}`, {}, signal);
    }
    previewFileStorageMigration(input, signal) { return this.request("/api/admin/storage/files/migrations/preview", { method: "POST", body: JSON.stringify(input) }, signal); }
    startFileStorageMigration(input, operationID, signal) { return this.request("/api/admin/storage/files/migrations", { method: "POST", body: JSON.stringify(input), headers: { "PgBase-Operation-ID": operationID } }, signal); }
    fileStorageMigration(id, signal) { return this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}`, {}, signal); }
    latestFileStorageMigration(signal) { return this.request("/api/admin/storage/files/migrations/latest", {}, signal); }
    async resumeFileStorageMigration(id, signal) { await this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}/resume`, { method: "POST" }, signal); }
    async cancelFileStorageMigration(id, signal) { await this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}/cancel`, { method: "POST" }, signal); }
    impersonateUser(id, durationSeconds = 300, signal) {
        return this.request(`/api/admin/users/${encodeURIComponent(id)}/impersonate`, { method: "POST", body: JSON.stringify({ durationSeconds }) }, signal);
    }
    async adopt(path, init, signal) {
        const generation = ++this.#generation;
        const session = await this.request(path, init, signal, true);
        if (generation !== this.#generation)
            throw new AdminAPIError(403, "session_changed");
        if (!session.csrfToken)
            throw new AdminAPIError(0, "invalid_session_response");
        this.#csrf = session.csrfToken;
        return { administrator: session.administrator, expiresAt: session.expiresAt };
    }
    request(path, init, signal, anonymous = false) {
        return this.readResponse(path, init, signal, "application/json", async (response) => await responseJSON(response, () => { throw new AdminAPIError(response.status, "invalid_response_body"); }), anonymous);
    }
    requestText(path, init, signal) {
        return this.readResponse(path, init, signal, "application/json", (response) => response.text());
    }
    requestBlob(path, init, signal) {
        return this.readResponse(path, init, signal, "application/gzip", (response) => response.blob());
    }
    /** One session boundary for JSON, exact text, downloads and HTTP failures. */
    async readResponse(path, init, signal, accept, read, anonymous = false) {
        const generation = this.#generation;
        const assertCurrent = () => {
            if (generation !== this.#generation)
                throw new AdminAPIError(403, "session_changed");
        };
        const headers = new Headers(init.headers);
        headers.set("Accept", accept);
        if (init.body !== undefined && !headers.has("Content-Type"))
            headers.set("Content-Type", "application/json");
        if (!anonymous && init.method && !["GET", "HEAD"].includes(init.method.toUpperCase()))
            headers.set("X-PgBase-CSRF", this.#csrf);
        let response;
        let body;
        try {
            response = await this.#fetch(new URL(path, this.baseURL), { ...init, headers, credentials: "include", signal });
            assertCurrent();
            body = response.ok ? await read(response) : await responseJSON(response, () => undefined);
        }
        catch (error) {
            // A late transport error must not act as a failure of the newer login.
            assertCurrent();
            throw error;
        }
        assertCurrent();
        if (!response.ok) {
            if (response.status === 401) {
                this.#csrf = "";
                this.#generation++;
            }
            const data = body;
            const requestId = typeof data?.error?.requestId === "string" && data.error.requestId ? data.error.requestId : response.headers.get("X-Request-ID") ?? undefined;
            throw new AdminAPIError(response.status, data?.error?.code ?? "request_failed", data?.error?.details, response.headers.get("Retry-After") ?? undefined, requestId);
        }
        return body;
    }
}
/** Keep the server-approved document bytes intact, including large JSON integers. */
function approvedDocumentJSON(raw) {
    let depth = 0;
    let start;
    for (let i = 0; i < raw.length; i++) {
        const char = raw[i];
        if (char === '"') {
            const from = i;
            while (++i < raw.length) {
                if (raw[i] === "\\")
                    i++;
                else if (raw[i] === '"')
                    break;
            }
            if (depth === 1 && start === undefined && JSON.parse(raw.slice(from, i + 1)) === "document") {
                let next = i + 1;
                while (/\s/.test(raw[next] ?? ""))
                    next++;
                if (raw[next] === ":") {
                    next++;
                    while (/\s/.test(raw[next] ?? ""))
                        next++;
                    start = next;
                    i = next - 1;
                }
            }
            continue;
        }
        if (char === "{" || char === "[")
            depth++;
        else if (char === "}" || char === "]") {
            depth--;
            if (start !== undefined && depth === 0)
                return raw.slice(start, i).trim();
        }
        else if (char === "," && depth === 1 && start !== undefined)
            return raw.slice(start, i).trim();
    }
    throw new AdminAPIError(0, "invalid_schema_import_preview");
}
