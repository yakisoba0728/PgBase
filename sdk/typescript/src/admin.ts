import { responseJSON } from "./response.js";

export type FieldType = "boolean" | "integer" | "bigint" | "numeric" | "text" | "timestamptz" | "uuid" | "jsonb" | "relation" | "file" | "editor" | "geoPoint" | "autodate" | "password";
export type FieldOptions = {
  maxSize?: number; convertURLs?: boolean; onCreate?: boolean; onUpdate?: boolean;
  minLength?: number; maxLength?: number; pattern?: string; autogeneratePattern?: string; format?: "email" | "url";
  allowedDomains?: string[]; deniedDomains?: string[]; allowedValues?: string[]; min?: string; max?: string;
  minSelect?: number; maxSelect?: number; maxFileSize?: number; mimeTypes?: string[]; thumbs?: string[]; protected?: boolean;
};
export type RelationInput = { targetCollection: string; cardinality: "single" | "multiple"; minSelect: number; maxSelect: number; onDelete: "restrict" | "cascade" | "set_null" };
export type FieldInput = { id?: string; name: string; type: FieldType; required?: boolean; unique?: boolean; indexed?: boolean; hidden?: boolean; presentable?: boolean; help?: string; default?: unknown; relation?: RelationInput; options?: FieldOptions };
export type FieldDefinition = Omit<FieldInput, "relation"> & { id: string; columnName: string; ordinal: number; relation?: Omit<RelationInput, "targetCollection"> & { targetCollectionId: string } };
/** Omitted policies use UUIDs when creating a collection. A bare text policy
 * uses 15 lowercase letters/digits. Custom text policies require all validation
 * options below; without autogeneratePattern, callers supply the record ID.
 * A collection's policy is immutable: omit it on updates or repeat its value. */
export type RecordIDPolicy =
  | { kind: "uuid"; minLength?: never; maxLength?: never; pattern?: never; autogeneratePattern?: never }
  | { kind: "text"; minLength?: never; maxLength?: never; pattern?: never; autogeneratePattern?: never }
  | { kind: "text"; minLength: number; maxLength: number; pattern: string; autogeneratePattern?: string };
export type CollectionDefinition = { id: string; name: string; tableName: string; recordId?: RecordIDPolicy; fields: FieldDefinition[]; indexes?: CompoundIndex[]; view?: ViewInput };
export type IndexKey = { field?: string; expression?: string; collation?: "C" | "POSIX"; order?: "asc" | "desc" };
/** fields, keys, and rawSql are mutually exclusive index definitions. */
export type CompoundIndex = { id?: string; name: string; unique: boolean; fields?: string[]; keys?: IndexKey[]; where?: string; rawSql?: string };
export type ViewFilter = { op: "all" | "any" | "eq" | "ne" | "lt" | "lte" | "gt" | "gte"; args?: ViewFilter[]; field?: string; value?: unknown };
export type SQLViewInput = { sql: string; dependencies?: string[]; source?: never; projection?: never; filter?: never };
export type ViewInput = { source: string; projection: string[]; filter?: ViewFilter; sql?: never } | SQLViewInput;
export type CollectionChange =
  | { operation: "create"; name: string; recordId?: RecordIDPolicy; fields?: FieldInput[]; indexes?: CompoundIndex[]; view?: ViewInput }
  | { operation: "update"; name: string; collectionId?: string; recordId?: RecordIDPolicy; fields: FieldInput[]; indexes?: CompoundIndex[]; view?: never }
  | { operation: "update"; name: string; collectionId?: string; recordId?: RecordIDPolicy; view: ViewInput; fields?: never; indexes?: never }
  | { operation: "delete"; name: string; fields?: never; indexes?: never; view?: never };
export type SchemaPlan = { baseVersion: number; checksum: string; definition: { name: string; tableName: string; recordId?: RecordIDPolicy; fields: Array<FieldInput & { ordinal: number }>; indexes?: CompoundIndex[]; view?: ViewInput }; sql: string[] };
export type SchemaOperation = { operationId: string; status: "running" | "unknown" | "committed" | "failed"; failureCode?: string };
export type SchemaDocumentCollection = { name: string; type?: "base" | "auth" | "view"; recordId?: RecordIDPolicy; fields?: FieldInput[]; indexes?: CompoundIndex[]; view?: ViewInput; dependsOn?: string[]; userAccess: boolean; rules: Record<string, unknown> };
export type SchemaDocumentAuthPolicy = {
  passwordEnabled: boolean; minimumPasswordBytes: number; maximumPasswordBytes: number; passwordPattern: string;
  identityFields: string[]; mfaEnabled: boolean; mfaDurationSeconds: number; mfaRule: string;
  otpEnabled: boolean; otpDurationSeconds: number; otpMaxAttempts: number;
};
/** Authentication settings paired by name with a type: "auth" collection. */
export type SchemaDocumentAuthCollection = {
  name: string; registrationEnabled: boolean; recordId?: RecordIDPolicy; fields?: FieldInput[];
  rules: Record<string, string | null>; policy: SchemaDocumentAuthPolicy; tokenTTLs?: Record<string, number>;
};
export type SchemaDocument = { format: "pgbase.schema/v1"; collections: SchemaDocumentCollection[]; authCollections?: SchemaDocumentAuthCollection[]; deleteMissing?: boolean };
export type AuthCollectionScaffold = { collection: SchemaDocumentCollection; authCollection: SchemaDocumentAuthCollection };
export type CollectionScaffolds = { base: SchemaDocumentCollection; auth: AuthCollectionScaffold; view: SchemaDocumentCollection };
export type CollectionTruncateResult = { name: string; truncated: true; recordsDeleted: number; filesDeleted: number; relationsDeleted: number };
export type SchemaImportPlan = { baseVersion: number; checksum: string; policyChecksum: string; changes: SchemaPlan[]; document: SchemaDocument; operationId?: string; idempotencyKey?: string };
export type SchemaImportResult = { operationId: string; status: "running" | "unknown" | "committed" | "failed"; version?: number; applied?: number };
export type AdministratorSession = { administrator: { id: string; email: string; createdAt: string }; expiresAt: string };
export type ImpersonatedUserSession = { token: string; user: { id: string; email: string; verified: boolean; createdAt: string }; expiresAt: string; impersonated: true; impersonatingAdministratorId: string };
/** `abandoned` is a run still recorded as running whose lease expired or was replaced. */
export type JobRunStatus = "running" | "succeeded" | "failed" | "superseded" | "abandoned";
/** `attempt` is 1 for an occurrence's first try; `error` is at most 1,024 characters. */
export type JobRun = { id: number; status: JobRunStatus; attempt: number; scheduledAt?: string; startedAt: string; finishedAt?: string; durationMs?: number; error?: string };
export type JobRunPage = { items: JobRun[]; nextCursor?: string; retention: { maximumRuns: number; maximumAgeSeconds: number } };
export type ScheduledJob = { id: string; name: string; schedule: string; enabled: boolean; registered: boolean; settingsManaged?: boolean; running: boolean; nextRunAt: string; lastStartedAt?: string; lastFinishedAt?: string; attempts: number; failed: boolean };
export type RequestLogPage = { items: Array<{ id: number; at: string; method: string; route: string; status: number; durationMs: number }>; nextBefore?: number; oldestId: number };
export type FileStorageSettings = { driver: "local" | "s3"; bucket: string; region: string; endpoint: string; accessKey: string; usePathStyle: boolean; secretConfigured: boolean; revision: number };
export type FileStorageUpdate = { driver: "local" | "s3"; bucket: string; region: string; endpoint: string; accessKey: string; usePathStyle: boolean; revision: number; secretKey?: string; clearSecret?: boolean };
export type FileStorageMigrationInput = Omit<FileStorageUpdate, "revision">;
export type FileStorageMigration = { id: string; status: "preview" | "copying" | "canceling" | "canceled" | "failed" | "ready" | "activating" | "committed"; copiedObjects: number; totalObjects: number; failure?: string; createdAt?: string; updatedAt?: string };
export type BackupStorageSettings = { driver: "local" | "s3"; bucket: string; prefix: string; region: string; endpoint: string; accessKey: string; usePathStyle: boolean; retention: number; secretConfigured: boolean; revision: number };
export type BackupStorageUpdate = Omit<BackupStorageSettings, "secretConfigured"> & { secretKey?: string; clearSecret?: boolean };
export type AppleClientSecretInput = { clientId: string; teamId: string; keyId: string; privateKey: string; duration: number };
export type AdministratorAccount = { id: string; email: string; active: boolean; createdAt: string; updatedAt: string };
export type AdministratorAccountPage = { items: AdministratorAccount[]; nextAfter?: string };
export type BackupEntry = { id: string; createdAt: string; size: number; postgresqlMajor: number; sha256?: string; storageFormat?: string; importedAt?: string };
export type BackupJob = { id: string; operation: "create" | "restore"; backupId: string; status: "running" | "completed" | "failed"; phase: string; error?: string; createdAt: string; updatedAt: string };

export class AdminAPIError extends Error {
  /** `requestId` is the server's request ID (error envelope or `X-Request-ID`), for matching the server request log. */
  constructor(readonly status: number, readonly code: string, readonly details: Record<string, string[]> = {}, readonly retryAfter?: string, readonly requestId?: string) { super(code); this.name = "AdminAPIError"; }
}

/** The preview binds the exact request body and replay identity. Inspect the
 * copy returned by preview; editing it cannot change what apply submits. */
export class ApprovedSchemaPlan {
  readonly #body: string;
  readonly #preview: string;
  readonly #operationID = crypto.randomUUID();
  readonly #idempotencyKey = crypto.randomUUID();
  constructor(change: CollectionChange, plan: SchemaPlan) {
    this.#body = JSON.stringify({ ...change, checksum: plan.checksum, baseVersion: plan.baseVersion });
    this.#preview = JSON.stringify(plan);
  }
  get preview(): SchemaPlan { return JSON.parse(this.#preview) as SchemaPlan; }
  get operationID(): string { return this.#operationID; }
  request(): { body: string; headers: Record<string, string> } {
    return { body: this.#body, headers: { "PgBase-Operation-ID": this.#operationID, "Idempotency-Key": this.#idempotencyKey } };
  }
}

/** A preview plus its exact approved JSON document. The apply body keeps this
 * private snapshot so hooks and large JSON integers survive preview. */
export class ApprovedSchemaImportPlan implements SchemaImportPlan {
  readonly baseVersion: number;
  readonly checksum: string;
  readonly policyChecksum: string;
  readonly changes: SchemaPlan[];
  readonly document: SchemaDocument;
  readonly operationId = crypto.randomUUID();
  readonly idempotencyKey = crypto.randomUUID();
  readonly #applyBody: string;
  constructor(preview: SchemaImportPlan, documentJSON: string) {
    this.baseVersion = preview.baseVersion;
    this.checksum = preview.checksum;
    this.policyChecksum = preview.policyChecksum;
    this.changes = preview.changes;
    this.document = preview.document;
    this.#applyBody = `{"document":${documentJSON},"baseVersion":${JSON.stringify(preview.baseVersion)},"checksum":${JSON.stringify(preview.checksum)}}`;
  }
  request(): { body: string; headers: Record<string, string> } {
    return { body: this.#applyBody, headers: { "PgBase-Operation-ID": this.operationId, "Idempotency-Key": this.idempotencyKey } };
  }
}

/** Browser administrator client. Cookies are managed by the browser and CSRF
 * tokens stay in memory. Use a same-origin URL; a public user token is a
 * separate identity and is never attached to administrator requests. */
export class PgBaseAdminClient {
  #csrf = "";
  #generation = 0;
  #transition = 0;
  #pendingAuth?: Promise<unknown>;
  readonly #fetch: typeof fetch;
  constructor(readonly baseURL: string, options: { fetch?: typeof fetch } = {}) { this.#fetch = options.fetch ?? globalThis.fetch.bind(globalThis); }

  login(email: string, password: string, options?: AbortSignal | { otpCode?: string; signal?: AbortSignal }): Promise<AdministratorSession> {
    const { otpCode, signal } = options && "aborted" in options ? { signal: options, otpCode: undefined } : options ?? {};
    return this.transitionAuth(() => this.adopt("/api/admin/auth/login", { method: "POST", body: JSON.stringify({ email, password, otpCode }) }, signal));
  }
  resume(signal?: AbortSignal): Promise<AdministratorSession> {
    return this.transitionAuth(() => this.adopt("/api/admin/session", {}, signal));
  }
  logout(signal?: AbortSignal): Promise<void> {
    return this.transitionAuth(async () => {
      const generation = this.#generation;
      await this.request("/api/admin/auth/logout", { method: "POST" }, signal);
      if (generation === this.#generation) { this.#csrf = ""; this.#generation++; }
    });
  }
  private transitionAuth<T>(apply: () => Promise<T>): Promise<T> {
    // The browser applies Set-Cookie before fetch resolves. Keep the cookie and
    // CSRF update together even when a later operation supersedes this result.
    const transition = ++this.#transition;
    const run = async () => {
      try {
        const result = await apply();
        if (transition === this.#transition) return result;
      } catch (error) {
        if (transition === this.#transition) throw error;
      }
      throw new AdminAPIError(403, "session_changed");
    };
    const operation = this.#pendingAuth ? this.#pendingAuth.then(run, run) : run();
    this.#pendingAuth = operation;
    const clear = () => { if (this.#pendingAuth === operation) this.#pendingAuth = undefined; };
    void operation.then(clear, clear);
    return operation;
  }
  catalog(signal?: AbortSignal): Promise<{ version: number; collections: Record<string, CollectionDefinition> }> { return this.request("/api/admin/collections", {}, signal); }
  generateAppleClientSecret(input: AppleClientSecretInput, signal?: AbortSignal): Promise<{ secret: string }> {
    return this.request("/api/admin/settings/apple/generate-client-secret", { method: "POST", body: JSON.stringify(input) }, signal);
  }
  scaffolds(signal?: AbortSignal): Promise<CollectionScaffolds> { return this.request("/api/admin/collections/scaffolds", {}, signal); }
  truncateCollection(name: string, signal?: AbortSignal): Promise<CollectionTruncateResult> {
    return this.request(`/api/admin/collections/${encodeURIComponent(name)}/truncate`, { method: "POST", body: JSON.stringify({ name }) }, signal);
  }
  async plan(change: CollectionChange, signal?: AbortSignal): Promise<ApprovedSchemaPlan> {
    // Snapshot before awaiting: caller edits while the preview runs must not
    // bind a different change to the server's returned checksum.
    const body = JSON.stringify(change);
    const plan = await this.request<SchemaPlan>("/api/admin/collections/plan", { method: "POST", body }, signal);
    return new ApprovedSchemaPlan(JSON.parse(body) as CollectionChange, plan);
  }
  apply(plan: ApprovedSchemaPlan, signal?: AbortSignal): Promise<CollectionDefinition | SchemaOperation | { deleted: boolean; name: string }> {
    return this.request("/api/admin/collections/apply", { method: "POST", ...plan.request() }, signal);
  }
  operation(id: string, signal?: AbortSignal): Promise<SchemaOperation> { return this.request(`/api/admin/schema-operations/${encodeURIComponent(id)}`, {}, signal); }
  exportSchema(signal?: AbortSignal): Promise<SchemaDocument> { return this.request("/api/admin/schema/export", {}, signal); }
  exportSchemaJSON(signal?: AbortSignal): Promise<string> { return this.requestText("/api/admin/schema/export", {}, signal); }
  /** Record and profile type declarations for the live schema, as `pgbase schema types` writes them. */
  schemaTypes(language: "ts" | "dart" = "ts", signal?: AbortSignal): Promise<string> { return this.requestText(`/api/admin/schema/types?lang=${language}`, {}, signal); }
  async previewSchemaImport(document: SchemaDocument, signal?: AbortSignal): Promise<ApprovedSchemaImportPlan> {
    return this.previewSchemaImportJSON(JSON.stringify(document), signal);
  }
  async previewSchemaImportJSON(documentJSON: string, signal?: AbortSignal): Promise<ApprovedSchemaImportPlan> {
    const raw = await this.requestText("/api/admin/schema/import/preview", { method: "POST", body: documentJSON }, signal);
    let preview: SchemaImportPlan;
    try { preview = JSON.parse(raw) as SchemaImportPlan; }
    catch { throw new AdminAPIError(0, "invalid_json_response"); }
    return new ApprovedSchemaImportPlan(preview, approvedDocumentJSON(raw));
  }
  applySchemaImport(plan: SchemaImportPlan, signal?: AbortSignal): Promise<SchemaImportResult> {
    const request = plan instanceof ApprovedSchemaImportPlan ? plan.request() : { headers: { "PgBase-Operation-ID": plan.operationId ?? "", "Idempotency-Key": plan.idempotencyKey ?? "" }, body: JSON.stringify({ document: plan.document, baseVersion: plan.baseVersion, checksum: plan.checksum }) };
    return this.request("/api/admin/schema/import/apply", { method: "POST", ...request }, signal);
  }
  schemaImportOperation(id: string, signal?: AbortSignal): Promise<SchemaImportResult> {
    return this.request(`/api/admin/schema/import/operations/${encodeURIComponent(id)}`, {}, signal);
  }
  logs(options: { before?: number; statusClass?: number } = {}, signal?: AbortSignal): Promise<RequestLogPage> {
    const query = new URLSearchParams();
    if (options.before !== undefined) query.set("before", String(options.before));
    if (options.statusClass !== undefined) query.set("statusClass", String(options.statusClass));
    return this.request(`/api/admin/logs?${query}`, {}, signal);
  }
  jobs(signal?: AbortSignal): Promise<{ items: ScheduledJob[]; workerEnabled: boolean }> { return this.request("/api/admin/jobs", {}, signal); }
  configureJob(id: string, schedule: string, enabled: boolean, signal?: AbortSignal, timezone?: string): Promise<void> { return this.request(`/api/admin/jobs/${encodeURIComponent(id)}`, { method: "PUT", body: JSON.stringify({ schedule, enabled, ...(timezone === undefined ? {} : { timezone }) }) }, signal); }
  queueJob(id: string, signal?: AbortSignal): Promise<void> { return this.request(`/api/admin/jobs/${encodeURIComponent(id)}/run`, { method: "POST" }, signal); }
  /**
   * One job's runs, newest first; pass the previous page's `nextCursor` as
   * `cursor`. The route is absent (404) when the process runs no job worker.
   */
  jobRuns(id: string, options: { cursor?: string; limit?: number } = {}, signal?: AbortSignal): Promise<JobRunPage> {
    const query = new URLSearchParams();
    if (options.limit !== undefined) query.set("limit", String(options.limit));
    if (options.cursor !== undefined) query.set("cursor", options.cursor);
    return this.request(`/api/admin/jobs/${encodeURIComponent(id)}/runs${query.size ? `?${query}` : ""}`, {}, signal);
  }
  fileStorageSettings(signal?: AbortSignal): Promise<FileStorageSettings> { return this.request("/api/admin/storage/files", {}, signal); }
  updateFileStorage(input: FileStorageUpdate, signal?: AbortSignal): Promise<FileStorageSettings> { return this.request("/api/admin/storage/files", { method: "PUT", body: JSON.stringify(input) }, signal); }
  async testFileStorage(signal?: AbortSignal): Promise<void> { await this.request("/api/admin/storage/files/test", { method: "POST" }, signal); }
  backupStorageSettings(signal?: AbortSignal): Promise<BackupStorageSettings> { return this.request("/api/admin/storage/backups", {}, signal); }
  updateBackupStorage(input: BackupStorageUpdate, signal?: AbortSignal): Promise<BackupStorageSettings> { return this.request("/api/admin/storage/backups", { method: "PUT", body: JSON.stringify(input) }, signal); }
  async testBackupStorage(signal?: AbortSignal): Promise<void> { await this.request("/api/admin/storage/backups/test", { method: "POST" }, signal); }
  administratorAccounts(options: { limit?: number; after?: string } = {}, signal?: AbortSignal): Promise<AdministratorAccountPage> {
    const query = new URLSearchParams();
    if (options.limit !== undefined) query.set("limit", String(options.limit));
    if (options.after !== undefined) query.set("after", options.after);
    const suffix = query.size === 0 ? "" : `?${query}`;
    return this.request(`/api/admin/administrators${suffix}`, {}, signal);
  }
  /** Requires the acting administrator's current password (403 `current_password_invalid` otherwise), like the other administrator-security changes. */
  createAdministrator(email: string, password: string, currentPassword: string, signal?: AbortSignal): Promise<AdministratorAccount> {
    return this.request("/api/admin/administrators", { method: "POST", body: JSON.stringify({ currentPassword, email, password }) }, signal);
  }
  setAdministratorActive(id: string, active: boolean, currentPassword: string, signal?: AbortSignal): Promise<AdministratorAccount> {
    return this.request(`/api/admin/administrators/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify({ currentPassword, active }) }, signal);
  }
  /** Replaces another administrator's password; the server refuses your own ID (409), which needs PATCH /api/admin/profile with the current password. */
  async setAdministratorPassword(id: string, newPassword: string, currentPassword: string, signal?: AbortSignal): Promise<void> {
    await this.request(`/api/admin/administrators/${encodeURIComponent(id)}/password-reset`, { method: "POST", body: JSON.stringify({ currentPassword, newPassword }) }, signal);
  }
  async revokeAdministratorSessions(id: string, signal?: AbortSignal): Promise<void> {
    await this.request(`/api/admin/administrators/${encodeURIComponent(id)}/revoke-sessions`, { method: "POST", body: "{}" }, signal);
  }
  backups(signal?: AbortSignal): Promise<{ items: BackupEntry[] }> { return this.request("/api/admin/backups", {}, signal); }
  createBackup(signal?: AbortSignal): Promise<BackupJob> { return this.request("/api/admin/backups", { method: "POST" }, signal); }
  uploadBackup(archive: Blob, signal?: AbortSignal): Promise<BackupEntry> {
    return this.request("/api/admin/backups/upload", { method: "POST", body: archive, headers: { "Content-Type": "application/gzip" } }, signal);
  }
  downloadBackup(id: string, signal?: AbortSignal): Promise<Blob> {
    return this.requestBlob(`/api/admin/backups/${encodeURIComponent(id)}`, {}, signal);
  }
  async deleteBackup(id: string, signal?: AbortSignal): Promise<void> {
    await this.request(`/api/admin/backups/${encodeURIComponent(id)}`, { method: "DELETE" }, signal);
  }
  restoreBackup(id: string, signal?: AbortSignal): Promise<BackupJob> {
    return this.request(`/api/admin/backups/${encodeURIComponent(id)}/restore`, { method: "POST" }, signal);
  }
  backupJob(id: string, signal?: AbortSignal): Promise<BackupJob> {
    return this.request(`/api/admin/backup-jobs/${encodeURIComponent(id)}`, {}, signal);
  }
  previewFileStorageMigration(input: FileStorageMigrationInput, signal?: AbortSignal): Promise<FileStorageMigration> { return this.request("/api/admin/storage/files/migrations/preview", { method: "POST", body: JSON.stringify(input) }, signal); }
  startFileStorageMigration(input: FileStorageMigrationInput, operationID: string, signal?: AbortSignal): Promise<FileStorageMigration> { return this.request("/api/admin/storage/files/migrations", { method: "POST", body: JSON.stringify(input), headers: { "PgBase-Operation-ID": operationID } }, signal); }
  fileStorageMigration(id: string, signal?: AbortSignal): Promise<FileStorageMigration> { return this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}`, {}, signal); }
  latestFileStorageMigration(signal?: AbortSignal): Promise<FileStorageMigration> { return this.request("/api/admin/storage/files/migrations/latest", {}, signal); }
  async resumeFileStorageMigration(id: string, signal?: AbortSignal): Promise<void> { await this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}/resume`, { method: "POST" }, signal); }
  async cancelFileStorageMigration(id: string, signal?: AbortSignal): Promise<void> { await this.request(`/api/admin/storage/files/migrations/${encodeURIComponent(id)}/cancel`, { method: "POST" }, signal); }
  impersonateUser(id: string, durationSeconds = 300, signal?: AbortSignal): Promise<ImpersonatedUserSession> {
    return this.request(`/api/admin/users/${encodeURIComponent(id)}/impersonate`, { method: "POST", body: JSON.stringify({ durationSeconds }) }, signal);
  }

  private async adopt(path: string, init: RequestInit, signal?: AbortSignal): Promise<AdministratorSession> {
    const generation = ++this.#generation;
    const session = await this.request<AdministratorSession & { csrfToken: string }>(path, init, signal, true);
    if (generation !== this.#generation) throw new AdminAPIError(403, "session_changed");
    if (!session.csrfToken) throw new AdminAPIError(0, "invalid_session_response");
    this.#csrf = session.csrfToken;
    return { administrator: session.administrator, expiresAt: session.expiresAt };
  }
  private request<T>(path: string, init: RequestInit, signal?: AbortSignal, anonymous = false): Promise<T> {
    return this.readResponse(path, init, signal, "application/json", async (response) =>
      await responseJSON(response, () => { throw new AdminAPIError(response.status, "invalid_response_body"); }) as T, anonymous);
  }
  private requestText(path: string, init: RequestInit, signal?: AbortSignal): Promise<string> {
    return this.readResponse(path, init, signal, "application/json", (response) => response.text());
  }
  private requestBlob(path: string, init: RequestInit, signal?: AbortSignal): Promise<Blob> {
    return this.readResponse(path, init, signal, "application/gzip", (response) => response.blob());
  }

  /** One session boundary for JSON, exact text, downloads and HTTP failures. */
  private async readResponse<T>(path: string, init: RequestInit, signal: AbortSignal | undefined,
    accept: string, read: (response: Response) => Promise<T>, anonymous = false): Promise<T> {
    const generation = this.#generation;
    const assertCurrent = () => {
      if (generation !== this.#generation) throw new AdminAPIError(403, "session_changed");
    };
    const headers = new Headers(init.headers);
    headers.set("Accept", accept);
    if (init.body !== undefined && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    if (!anonymous && init.method && !["GET", "HEAD"].includes(init.method.toUpperCase())) headers.set("X-PgBase-CSRF", this.#csrf);
    let response: Response;
    let body: unknown;
    try {
      response = await this.#fetch(new URL(path, this.baseURL), { ...init, headers, credentials: "include", signal });
      assertCurrent();
      body = response.ok ? await read(response) : await responseJSON(response, () => undefined);
    } catch (error) {
      // A late transport error must not act as a failure of the newer login.
      assertCurrent();
      throw error;
    }
    assertCurrent();
    if (!response.ok) {
      if (response.status === 401) { this.#csrf = ""; this.#generation++; }
      const data = body as { error?: { code?: string; details?: Record<string, string[]>; requestId?: unknown } } | undefined;
      const requestId = typeof data?.error?.requestId === "string" && data.error.requestId ? data.error.requestId : response.headers.get("X-Request-ID") ?? undefined;
      throw new AdminAPIError(response.status, data?.error?.code ?? "request_failed", data?.error?.details, response.headers.get("Retry-After") ?? undefined, requestId);
    }
    return body as T;
  }
}

/** Keep the server-approved document bytes intact, including large JSON integers. */
function approvedDocumentJSON(raw: string): string {
  let depth = 0;
  let start: number | undefined;
  for (let i = 0; i < raw.length; i++) {
    const char = raw[i];
    if (char === '"') {
      const from = i;
      while (++i < raw.length) {
        if (raw[i] === "\\") i++;
        else if (raw[i] === '"') break;
      }
      if (depth === 1 && start === undefined && JSON.parse(raw.slice(from, i + 1)) === "document") {
        let next = i + 1;
        while (/\s/.test(raw[next] ?? "")) next++;
        if (raw[next] === ":") {
          next++;
          while (/\s/.test(raw[next] ?? "")) next++;
          start = next;
          i = next - 1;
        }
      }
      continue;
    }
    if (char === "{" || char === "[") depth++;
    else if (char === "}" || char === "]") {
      depth--;
      if (start !== undefined && depth === 0) return raw.slice(start, i).trim();
    } else if (char === "," && depth === 1 && start !== undefined) return raw.slice(start, i).trim();
  }
  throw new AdminAPIError(0, "invalid_schema_import_preview");
}
