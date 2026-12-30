# PgBase TypeScript SDK

Use an explicit auth realm for public users:

```ts
const members = client.realm("members");
const session = await members.register("person@example.com", "password");
await members.updateProfile({ displayName: "Person" });
const { authorizationUrl } = await members.oauthStart("github", "http://localhost:5173/callback");
location.assign(authorizationUrl);
```

`oauthWithBrowser` sends `requireCodeVerifier: true` and completes with the returned `codeVerifier`, so a leaked callback URL alone cannot finish the flow. Redirect flows that start and complete on different page loads opt in with `oauthStart(provider, redirectUri, { requireCodeVerifier: true })` (also `oauthLink` and `oauthStartAndOpen`), keep `codeVerifier` across the redirect themselves, and pass it as `oauthComplete(..., { codeVerifier })` or `oauthCompleteFromURL(..., { codeVerifier })`. Servers before v0.5.0 reject the opt-in with 400. `oauthUnlink(provider)` removes a linked provider from the signed-in user, and `avatar()` returns that user's stored OAuth avatar as a `Blob` (the route needs the bearer, so use `URL.createObjectURL` rather than a plain image URL).

`members.login` raises `MFAChallengeError` when a challenge must be completed. Tokens live only in the supplied `AuthStore`; pass `browserTokenStorage(localStorage)` only when persistent browser storage is intended.

The existing `TokenStorage` / `browserTokenStorage` contract stores only the opaque token; a newly constructed store has no cached record. To persist both together, opt into `new AuthStore(browserAuthStorage(localStorage))`, or implement the synchronous `AuthStateStorage` interface (`read`, `write`, `clear`). `browserAuthStorage` uses the separate default key `pgbase.user.auth`, stores one JSON snapshot, and ignores malformed stored snapshots. `save` writes token and record together; `clear` removes both. It does not migrate the existing `pgbase.user.token` key. Tabs that share `browserAuthStorage(localStorage)` or `browserTokenStorage(localStorage)` stay in step through the browser's `storage` event: when another tab logs in, refreshes (refresh tokens are single-use, so the old token stops working everywhere) or logs out, this tab's `AuthStore` adopts the stored state as a new generation, so its pending requests reject with `session_changed` and realtime stops as on any auth change. A logout in a tab that has not yet seen another tab's newer session clears only its own copy and leaves the newer stored session in place; any stored session this tab saved, restored or adopted is still removed, including one it later replaced without writing (`loadFromCookie`) or failed to overwrite. Custom storages can opt in by implementing `subscribe(listener)`; call `auth.dispose()` to stop following a store you discard. Tokens remain opaque: `isValid` means a nonempty token exists, not that the server has verified it. Full-state persistence stores JSON-compatible record data; select the storage mechanism appropriate to your application.

Discover allowed sign-in methods and rotate a user token through the same explicit realm:

```ts
const methods = await members.methods();
if (methods.otpEnabled) await members.requestOTP("person@example.com");
const refreshed = await members.refresh(); // AuthStore now contains refreshed.token
```

TOTP enrollment is completed with `beginTOTPEnrollment` and `confirmTOTPEnrollment`. Removing the factor requires both the current password and a current TOTP code: `await client.disableTOTP(password, code)`.

Refresh tokens are single-use. The SDK saves a replacement only after it validates the complete response. If the refresh request may have reached the server but its response was lost, the old token might already be invalid and the replacement cannot be recovered; clear local auth and have the user sign in again rather than retrying with the old token.

## Anonymous (public) collections

A signed-out visitor reads or writes a collection that opted in to anonymous access through the public scope:

```ts
const posts = client.records<{ title: string }>("posts", { scope: "public" });
const page = await posts.list({ filter: "published = true" });
await client.batch(operations, { scope: "public" });
await client.batchMultipart(requests, files, { scope: "public" });
```

The scope maps to `/api/v1/public/collections/...` and never sends the `Authorization` header, even when a user is signed in, because the anonymous routes refuse one. `batchMultipart` always sends the `requests` part before the file parts, as anonymous batches require. The default scope stays `"user"`. Record event streams (`events()`) are user-only and reject with `unsupported_record_scope`; guests subscribe through `client.realtime.subscribe`.

## File uploads

`files(collection, recordID).upload(field, blob, filename)` and `batchMultipart` send only the part of each filename after the last `/` or `\`. For example, `C:\fakepath\(final).txt` becomes `(final).txt`. Set the Blob's media type to match its contents, for example `new Blob(["hello"], { type: "text/plain" })`.

An empty name or a path ending in either separator fails locally. `upload` rejects with `invalid_file` before reading the Blob. `batchMultipart` throws `invalid_batch_file` before sending the batch.

## Protected file downloads

`files(collection, recordID).mintDownloadToken(fileID)` returns a short-lived token, and `download(fileID, token, variant?, signal?)` fetches the bytes as a `Blob` with the current bearer. The download URL from `downloadURL` still needs that bearer, so it works with `fetch` but not as a plain `<img src>`, `<a href>` or `window.open` target; for display use `URL.createObjectURL(await files.download(fileID, token))`, and for files of a public field use `FileInfo.publicUrl`. Errors map like other requests, including `503 file_busy` with `retryAfter`, and a download that finishes after an auth change rejects with `session_changed`. Identical concurrent downloads do not cancel each other.

## Request bodies

Low-level `send` defaults string bodies to `application/json` and preserves an explicit `Content-Type`. When sending JSON bytes in a `Uint8Array` or `ArrayBuffer`, set the header yourself. For `FormData`, omit it so `fetch` can supply the multipart boundary.

```ts
await client.send("/api/v1/user/collections/notes/records", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: new TextEncoder().encode(JSON.stringify({ title: "Hello" })),
});
```

## Request cancellation

Public-client GET/HEAD requests automatically cancel an older pending request with the same method and exact request path, including collection, record ID and serialized query/projection. The registration lasts through response body consumption. Different query strings remain independent; parameters are not reordered to canonicalize equivalent queries. Mutations participate only when given an explicit `requestKey`; cancellation cannot prove that a write was rolled back.

Record `list`, `get`, `getWithETag`, their JSON variants, and projection-bearing create/update methods accept `requestKey` in their options. Use `{ requestKey: "record-editor" }` to group requests and `client.cancelRequest("record-editor")` to stop the active one. `{ requestKey: null }` opts an individual request out; `client.autoCancellation = false` disables the registry globally. `client.cancelAllRequests()` stops registered requests. These options stay out of query strings. A caller-provided `AbortSignal` continues to work with either setting. Low-level `send` exposes the same `RequestOptions`; administrator requests and long-lived SSE streams do not use the public-client registry.

Parsed and exact-text response methods reject interrupted body reads. Parsed methods reject malformed success JSON with `invalid_response_body`; status 204 is a valid empty success. HTTP errors retain structured server details when valid JSON is available, and body transport failures retain their original error instead of masquerading as success. `PgBaseError.requestId` (and `AdminAPIError.requestId`) carries the server request ID from the error envelope, or from the `X-Request-ID` header when the body has none; log it to find the failing request in the server request log. `MFAChallengeError` keeps the ETag, `Retry-After` and request ID of the response that raised it.

Low-level `send(path, init, options)` accepts cancellation in `init.signal` as well as `options.signal`. If both are present, aborting either cancels the full request, including response-body reads, with that signal's reason. It does not turn cancellation into a successful empty result.

## User session lifetime

JSON/exact-text requests and file uploads belong to the `AuthStore` generation in which they started. Replacing or clearing auth state (including cookie import or successful token refresh) makes a pending older success, HTTP failure or transport failure reject with `PgBaseError(403, "session_changed")`. This also applies when multiple clients share one store. File preparation is included: a file selected under one identity cannot finish hashing and then start its upload with a replacement identity's token. Existing Realtime streams already stop on auth changes.

A current login or refresh can still adopt its own replacement token after its guarded response is read. A stale login/refresh now rejects instead of returning a session it did not adopt; refresh-before-logout ordering still revokes the rotated token, and an explicit newer login is preserved. A generation change can therefore discard a concurrent read even when refresh keeps the same user. Use separate stores for deliberately independent identities.

Authentication completion checks the generation again immediately before adoption and after its own save. Concurrent completions that already read their bodies cannot both return conflicting sessions: one adoption invalidates the other. Reentrant persistence/listener changes also invalidate the old result; a persistence failure under the still-current self-adopted session keeps its original error. SDK response mapping and upload helpers check through their final asynchronous work. Once a Promise has fulfilled, later auth changes cannot retract that value or prevent a delayed consumer callback; applications must clear their own caches/subscriptions on auth change.

`changePassword` and `confirmEmailChange` clear the local session only when the server confirms the change (it revokes every session then) or when the outcome is unknown: a 5xx or a transport failure, where the change may have committed. A definite 4xx rejection, such as a wrong current password (401 `invalid_credentials`), a password that fails policy (400) or an expired email-change link, keeps the local session. `logout` still clears it on every outcome.

Migration: handle `session_changed` as an obsolete result, discard session-specific UI/cache state, and issue a fresh read if appropriate. No mutation is retried automatically: it may already have committed under the original identity. This check does not cancel server-side work, revoke previously returned download URLs, or control requests the application sends directly with `fetch`.

## Administrator session lifetime

Cookie-changing operations on one administrator client run in order. Resume the
session after a different client or browser tab changes the shared cookie.

Administrator JSON, exact-text and backup-download requests belong to the session generation in which they started. Starting a new `login`/`resume`, completing logout, or accepting a current-session 401 invalidates responses from the previous generation, including delayed bodies and HTTP/transport failures. Such requests reject with `AdminAPIError(403, "session_changed")`; old identity/data cannot be published into the new login by a late SDK result. A current-session error keeps its original status/details.

Migration: callers that previously consumed a stale successful response or handled an old 401 after another login must now discard `session_changed`, clear their own session-scoped caches and issue a fresh read when appropriate. Do not automatically retry a mutation: the server may already have committed it. This guards one client instance's local lifetime; it does not detect a cookie changed by another browser tab without `resume`/`login` on that instance, or cancel an in-flight browser Set-Cookie update.

## Realtime status and recovery

The existing `subscribe` callbacks keep receiving record/application events. Opt into shared-session status and asynchronous errors separately:

```ts
const stopObserving = client.realtime.onStatus((status) => {
  console.log(status.state, status.attempt, status.lastEventId);
  if (status.error) console.error(status.source, status.error);
});
await client.realtime.subscribe("notes/*", (event) => console.log(event));
// Later: stopObserving() removes this observer without unsubscribing records.
```

`subscribeMany(topics, listener)` registers a group with one server replacement and returns one disposer for the group. During reconnect, an added group waits for the established subscriptions to be restored before requesting admission.

Concurrent `subscribe` calls run in call order. Calls that queue behind an in-flight subscription share one server replacement, so N concurrent calls (for example under `Promise.all`) cost at most two replacements after the connection is up rather than N. The first connection handshake installs only the first call's topics. If a shared replacement fails, the server keeps its previous list and each queued call is retried alone, so only the call whose topic was denied rejects.

`onStatus` immediately delivers an immutable snapshot; `realtime.status` returns the current snapshot. States are `connecting`, `connected`, `reconnecting`, and `stopped`. Stopped reasons are `terminal`, `exhausted`, `unsubscribed`, or `reset`; the initial stopped snapshot has no reason. Reconnecting notices include the next attempt and original error. Empty sessions consume the reconnect budget even after a successful handshake; delivering an event to a subscribed topic resets it, and so does a connected session that lasted at least 30 seconds, so the server closing a quiet stream at the end of its 30-minute lifetime never uses up the budget. `records(name).events()` follows the same rule and also resets its budget on each advancing `cursor` checkpoint. A terminal `PB_ERROR` or HTTP failure (status 400, 401, 403, 410 or 413) preserves its `PgBaseError` code, including `cursor_expired`, `invalid_cursor` and `request_too_large` (a subscription list whose replacement body exceeds 128 KiB), and stops retries. Initial readiness still rejects as before.

Synchronous throws and rejected promises from event callbacks are reported with `source: "listener"` and `topic`, leaving delivery and connection state intact. Application helpers preserve the original application topic in these notices. Status observer failures are isolated and do not recursively produce notices. Async callbacks are not awaited, so an application needing ordered asynchronous processing must serialize its own work.

If a status observer changes the lifecycle synchronously, remaining observers receive the new snapshot; the superseded snapshot is not delivered afterward. Resetting or stopping from a reconnect notice interrupts its pending backoff immediately, including cancellation before the wait starts.

Ordinary unsubscribe/resubscribe retains the exact numeric replay cursor. The cursor belongs to the principal that received it: a token refresh for the same user (same `auth.record.id`) keeps it, while signing in as another user, signing out to a guest, or saving a token without a user record starts the next stream without `Last-Event-ID`. When history has expired, call `await client.realtime.resetCursor()` to stop all subscriptions and discard that cursor, then reconcile current data and subscribe again. Reset does not fetch a snapshot, restore subscriptions, or recover expired events; the application owns reconciliation with concurrent writes. Observers remain registered across reset. Numeric checkpoint IDs may repeat across overlapping topic events and are never used to discard such events.

## Signup profiles

Password registration and OAuth completion accept typed custom profile fields:

```ts
await members.register<{ displayName: string; newsletter: boolean }>(
  "person@example.com", "password",
  { profile: { displayName: "Person", newsletter: false }, fields: "id,email" },
);
await members.oauthComplete("github", state, code, {
  profile: { displayName: "Person" },
});
```

`AuthCreationOptions<T>.profile` maps to the JSON request body's `fields` object. The existing `fields` option stays a response projection query parameter. The same option works in `oauthCompleteFromURL` and `oauthWithBrowser`, and existing `AbortSignal` argument forms remain accepted. Profile values use ordinary JavaScript JSON serialization; no implicit exact-number conversion is applied. The server validates custom fields and create rules during new-user creation. Omitted profile input preserves existing behavior; it cannot bypass required schema fields. Nonempty profiles on an existing OAuth login/link are rejected rather than updating that account. Signup responses remain sessions; read custom attributes through `members.profile()`.

## Exact JSON record I/O

Use `createWithETag` or `updateWithETag` when you need to distinguish a full response from an ID-only success. If `enrichmentFailed` is true, the write committed and `record` contains only `id`. Save the returned ETag and refetch that ID to recover the fields. The same flag is available on `createJSON` and `updateJSON`. The body-only `create` and `update` methods continue to return the response body directly, including an ID-only body when enrichment fails.

Ordinary `list`, `get`, `create` and `update` methods use JavaScript objects and native JSON parsing/serialization. JSONB values outside JavaScript's number precision can therefore be rounded, including large integers and long decimals. For exact values, use the opt-in JSON text methods:

```ts
const records = client.records("measurements");
const pageJSON = await records.listJSON({ limit: 20 });
const { recordJSON, etag } = await records.getJSON("CaseSensitive01");

// Keep precise numbers in JSON text or use a lossless JSON library of your choice.
const inputJSON = '{"id":"CaseSensitive02","payload":{"count":9007199254740993,"ratio":0.123456789012345678901}}';
const created = await records.createJSON(inputJSON, "create-measurement-0001");
if (created.etag) {
  await records.updateJSON("CaseSensitive02", '{"payload":{"ratio":0.123456789012345678902}}', created.etag);
}
```

`list({ total: true })` adds `totalItems` (counted up to 10,000; `totalCapped` reports more) to the first page; `iterate` never asks for it. `iterate` reads 200-row cursor pages, the server's maximum, unless `limit` sets another size; the server may still shorten a page that would exceed its response budget. `listJSON` returns the complete page JSON envelope, including `items` and optional `nextCursor`. `getJSON`, `createJSON` and `updateJSON` return the response body as `recordJSON` and the response ETag as `etag`. Numbers remain exactly as received in the server's JSON text. Mutations send the supplied JSON object text verbatim for server validation. The server may normalize JSONB formatting, so equivalent JSON can round-trip with different whitespace or number spelling. Parsing these strings with native `JSON.parse`, or constructing them from already rounded JavaScript numbers, loses the precision benefit. Use a lossless parser to inspect page items while preserving exact values.

The JSON methods accept the same query/projection options and `AbortSignal` argument forms as their parsed counterparts. They use the same bearer authentication and `PgBaseError` status/details/ETag handling. A failed or interrupted response body rejects instead of returning partial JSON. Requests are not automatically retried. After an uncertain create response, explicitly retry the **same JSON body and idempotency key**. Updates use `If-Match`; after an uncertain update response, read the record again and reconcile its current ETag before retrying. Cancellation does not prove a mutation was rolled back. Batch, auth profile, and realtime methods retain their existing native JSON behavior.

A records file written by the administrator UI's **Export** is meant for the UI's **Import** ([record data import](../../docs/schema-import-export.md#record-data)). That importer keeps every value exact and resumes from a refused chunk. If you replay such a file with `batch` or `batchRequests` instead, parse it with a lossless JSON parser and keep `bigint`/`numeric` values as strings. The batch methods serialize with native `JSON.stringify`, so JSONB numbers beyond double precision are rounded.

## Typed collections

Generate record types from your schema and pass the `Collections` map to the client:

```sh
pgbase schema types --lang ts --out src/pgbase-types.ts
```

```ts
import { PgBaseClient } from "@pgbase/sdk";
import type { AuthRealms, Collections } from "./pgbase-types";

const client = new PgBaseClient<Collections>("https://api.example.com");
const posts = client.records("posts");        // Records<PostsRecord, PostsCreate & RecordModifiers>
const post = await posts.get(id);              // post.price is an exact decimal string
await posts.create({ title: "Hello", price: "9.99" }, "create-post-0001"); // checked against PostsCreate
const profile = await client.realm("members").profile<AuthRealms["members"]["profile"]>();
```

`records(name)` infers the record type for each name in the map. `create` takes the generated create input plus the `field+`, `+field` and `field-` modifiers. `update` and `updateWithETag` accept a subset of those writable fields and the current ETag. Pass the record ID as the first argument and omit it from the patch. For example, a required relation can be `null` in a response when its target is hidden. A patch can omit that relation or supply an ID, but cannot set it to `null`. Views map to `create: never`, which rules out both creates and updates.

With `fields`, the record methods infer the requested keys from a comma-separated string literal. For example, `await posts.get(id, { fields: "id,title" })` returns `Pick<PostsRecord, "id" | "title">`. Omitting `fields` keeps the full record type. A dynamic string or an unrecognized projection returns `Partial<PostsRecord>`. The client methods `iterate`, `batch` and `batchRequests` also use partial records when a projection is supplied.

File fields are omitted from generated record types. For a multipart batch, `batchMultipart<PostsRecord>` accepts a file reference such as `body: { cover: { $file: "part1" } }` with a matching entry in the files map.

Names outside the map and clients constructed without the type parameter default to `RecordData`. You can also supply a record type explicitly with `records<T>(name)`. Regenerate the file whenever the schema changes, for example in CI from an exported document with `--schema pgbase-schema.json`. The server's wire types are documented in `docs/schema-import-export.md`. Administrator tools can download the same file with `adminClient.schemaTypes("ts")`.

## Text record identities

Record IDs default to UUIDs. Set a `recordId` policy when creating a collection to use exact, case-sensitive text IDs:

```ts
import type { CollectionChange, RecordIDPolicy } from "@pgbase/sdk";

const recordId: RecordIDPolicy = {
  kind: "text", minLength: 1, maxLength: 32, pattern: "^[A-Za-z0-9]+$",
};
const change: CollectionChange = {
  operation: "create", name: "notes", recordId,
  fields: [{ name: "title", type: "text" }],
};
// Use the administrator plan/apply flow below to create the collection.
await client.records<{ id: string; title: string }>("notes").create(
  { id: "CaseSensitive01", title: "An exact text ID" }, "create-note-0001",
);
```

`{ kind: "text" }` uses the server's default 15-character lowercase alphanumeric IDs and generator. Custom text policies require `minLength`, `maxLength` and `pattern`; supply `autogeneratePattern` to generate missing IDs, or provide `id` on every create. The server validates ID characters and policy limits. IDs are preserved exactly by the SDK, including relation IDs. A collection's record ID policy is immutable after creation; omit it on updates to retain the existing policy. UUID collections omit `recordId` in catalog/plan/export responses. Both ordinary and batch create inputs accept an optional string `id` for text collections.

Schema transfers also preserve authentication collections through optional `SchemaDocument.authCollections`. Each `SchemaDocumentAuthCollection` carries registration settings, nullable string rules, `SchemaDocumentAuthPolicy`, optional token TTLs, and optional `recordId`. Keep an auth entry paired by name with its `collections` entry (`type: "auth"`) and preserve the same text ID policy in both entries when transferring an exported document. The existing export and import preview/apply methods retain these values; importing into an existing auth collection cannot change its record ID policy. Documents without `authCollections` remain supported.

## Administrator schema and operations client

Use `PgBaseAdminClient` in a same-origin browser administrator tool. The browser keeps the session cookie; the client holds the CSRF token only in memory. It is separate from the public-user `PgBaseClient`.

`scaffolds()` returns schema-document templates: `base`, `view`, and `auth: { collection, authCollection }`. Pair the two auth templates by name in `SchemaDocument.collections` and `SchemaDocument.authCollections`; they are not plan/apply `CollectionChange` operations.

```ts
import { PgBaseAdminClient } from "@pgbase/sdk";
const admin = new PgBaseAdminClient(window.location.origin);
await admin.resume(); // or login(email, password)
const catalog = await admin.catalog();
const collection = catalog.collections.posts;
const change = {
  operation: "update" as const,
  name: collection.name,
  fields: collection.fields.map(({ id, name, type, required, unique, indexed, options, default: defaultValue, relation }) => ({
    id, name: name === "title" ? "headline" : name, type, required, unique, indexed, options,
    default: defaultValue,
    relation: relation ? {
      targetCollection: Object.values(catalog.collections).find(item => item.id === relation.targetCollectionId)!.name,
      cardinality: relation.cardinality, minSelect: relation.minSelect, maxSelect: relation.maxSelect, onDelete: relation.onDelete,
    } : undefined,
  })),
};
const planned = await admin.plan(change);
console.log(planned.preview.sql); // inspect the exact preview before applying
const result = await admin.apply(planned);
// Retry the same planned object if the response was lost; it reuses operation IDs.
console.log(result, await admin.operation(planned.operationID));
```

Existing field IDs preserve data when a field is renamed. Omitted options preserve the current constraints; `{}` clears them. `FieldOptions` covers text length/pattern/autogeneration, email/URL allow and deny domains, choices, numeric decimal bounds and JSONB multi-select counts. Required follows SQL NULL semantics for ordinary scalars; editor/password also reject empty strings, geoPoint rejects the zero point, and files require an attached value. See [advanced field contracts](../../docs/advanced-fields.md). The client also exposes `logs`, `jobs`, `configureJob`, `queueJob` and `jobRuns(id, { cursor?, limit? })`, which pages one job's run history newest first (`nextCursor` feeds the next call; the route is absent, 404, when the process runs no job worker).

Administrator account management uses `administratorAccounts`, `createAdministrator`, `setAdministratorActive`, `setAdministratorPassword`, and `revokeAdministratorSessions`. Destructive calls are explicit named methods and use the same in-memory CSRF credential as the other administrator mutations. `createAdministrator`, `setAdministratorActive` and `setAdministratorPassword` take the acting administrator's current password as their last argument before the signal; the server answers 403 `current_password_invalid` without it.

Schema document imports have a distinct receipt route. Poll an apply result with `schemaImportOperation(result.operationId)`; `operation(id)` polls collection plan/apply receipts instead.

## Storage administration and advanced fields

`FieldType` and `FieldOptions` include editor, geoPoint, autodate and password contracts. Password responses contain an empty string; autodates are generated by the server.

`PgBaseAdminClient` exposes `fileStorageSettings`, `updateFileStorage`, `testFileStorage` and their `backupStorage*` counterparts. File migration has preview/start/status/latest/resume/cancel methods. Generate one operation UUID before Start and reuse it after an uncertain response; recover with `fileStorageMigration(id)` instead of starting a second operation. Settings updates bind the current revision, and the API never returns the secret key.

See [file storage and migration](../../docs/storage-settings.md) and [independent backup S3 storage](../../docs/backup-s3.md) for destination changes and failure recovery.

Managed backup archives use `backups`, `createBackup`, `uploadBackup`, `downloadBackup`, `deleteBackup`, `restoreBackup`, and `backupJob`. Upload accepts an owned `Blob` and sends it as `application/gzip`; download returns a fresh `Blob`. Create and restore return job receipts for polling. A running job recovered after a server restart is returned as failed with phase `interrupted`. The server does not define idempotency keys for these operations, so an interrupted mutation must be reconciled through the archive list or known job receipt before retrying.


Native `records.events()` emits change metadata (record ID, operation, version),
not record data. Its legacy `fields` option is deprecated; nonempty projections
reject locally before HTTP. Use shared `realtime.subscribe()` topics for filtered
or projected record payloads.

Logout waits for an already pending refresh, then revokes its replacement token.
A newer explicit sign-in remains active. Do not retry an uncertain refresh with
its old single-use token.
