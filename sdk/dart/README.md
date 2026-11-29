# PgBase Dart SDK

`pgbase` is a local Dart and Flutter client for PgBase's versioned HTTP API.
It is intentionally not publishable and does not claim PocketBase SDK
compatibility.

Use a caller-selected `AuthStorage` only when the application has an
appropriate secure persistence mechanism. The default `AuthStore` is memory
only. Administrator sessions use cookies and in-memory CSRF state through a
separate `PgBaseAdminClient`; never pass a user bearer token to it.

The public client exposes the complete TOTP lifecycle through
`beginTotpEnrollment`, `confirmTotpEnrollment`, and `disableTOTP`. The admin
client exposes native administrator-account and managed-backup routes. Backup
uploads accept an `UploadSource` so the archive is streamed with its declared
length and `application/gzip`; downloads return the exact response bytes.
Mutating admin helpers retain the login cookie and CSRF token. A restore starts
the server's native restore job and does not invent an approval or idempotency
contract; inspect it with `backupJob`.

## User session lifetime

User JSON, record, batch, file-upload and download operations belong to the
`AuthStore` generation in which they started, including when clients share a
store. Replacing, restoring, importing or clearing auth state, or successfully
refreshing a token, makes a pending older success/HTTP/transport result reject
with `PgBaseError(403, 'session_changed')`. File hashing belongs to the same
scope: a prepared file cannot start its upload using a replacement user's token.
Existing Realtime streams already stop on auth changes.

Current login/refresh operations still adopt their own guarded response, and
refresh-before-logout still revokes the rotated token. A stale login/refresh now
rejects instead of returning an unadopted session, and preserves an explicit
newer login. Refresh also invalidates concurrent old-generation reads when the
user is unchanged. Use separate stores for deliberately independent identities.

Auth completion checks again at adoption and accounts for exactly its own
generation increment while awaiting persistence. If another save or clear occurs
during that wait, the older completion rejects; a persistence failure for the
still-current self-adopted identity keeps its original error. Once a Future has
completed, later auth changes cannot retract its value or stop a delayed consumer
callback. Applications must clear their own caches/subscriptions on auth change.

`changePassword` and `confirmEmailChange` clear the local session only when the
server confirms the change (it revokes every session then) or when the outcome is
unknown: a 5xx or a transport failure, where the change may have committed. A
definite 4xx rejection, such as a wrong current password, a password that fails
policy or an expired email-change link, keeps the local session. `logout` still
clears it on every outcome.

Migration: discard `session_changed`, clear session-specific caches, and issue a
fresh read when appropriate. Never automatically retry a write: it may already
have committed under the original identity. The guard does not cancel remote
work, revoke previously issued download URIs, or cover caller-owned direct
`transport` requests.

## Administrator session lifetime

Cookie-changing operations on one administrator client run in order. Resume the
session after a different client or browser tab changes the shared cookie.

Consume `downloadBackupStream(id)` into a sink for large archives. Its chunks
are bound to the current administrator session. Discard a partial destination if
the stream is cancelled or fails.

Administrator requests, including backup uploads/downloads, are bound to their
client's local session generation through complete response-body collection.
After a new login/resume, logout, or current-session 401 invalidates that
generation, older success responses and HTTP/transport failures reject with
`PgBaseError(403, 'session_changed')`. An older concurrent login also rejects
instead of returning an identity that no longer owns the client's cookie/CSRF.
Current-session errors retain their original status and details.

Migration: discard `session_changed` and clear session-specific caches in your
application. Reissue a read under the new identity if needed; do not automatically
retry writes, which may already have committed. This local lifetime check cannot
detect a cookie changed outside this client without a new `resume`/`login`, or
control an external cookie-capable transport's own cookie updates.

`confirmTotpEnrollment` always returns the server-authored recovery-code
object. Its older named `fields` parameter is deprecated and ignored for source
compatibility because the native confirmation route does not support response
projection. New callers should omit it.

The existing `AuthStorage` interface persists only the opaque token. To restore
the cached user as well, implement `AuthStateStorage` and configure
`AuthStore(stateStorage: storage)`, then `await auth.restore()` on startup.
`AuthState` holds the token and immutable `User` together. Configure one storage
interface at a time. Save, clear and restore operations are serialized; an old
restore cannot replace a newer in-memory state. A storage implementation chooses
its own encoding and secure persistence. `isValid` means a nonempty token is
present, not that it has been verified by the server.

Public-client GET/HEAD requests cancel an older pending request with the same
method and exact serialized URL, including the collection, record ID and query.
This remains active until the complete response body is read. Mutations remain
independent unless a low-level `request`/`recordRequest` supplies a `requestKey`.
Record `list`/`getList` options and `get`/`getWithEtag` accept a custom `requestKey`
or `autoCancel: false` to opt out. Cancellation metadata never goes into the URL;
query parameters are not sorted. An empty explicit key retains the default
method/URL grouping. `client.autoCancellation(false)` disables registration;
`cancelRequest(key)` and `cancelAllRequests()` cancel registered requests.
Caller `CancellationToken`s remain supported. Cancellation cannot prove that a
write was rolled back. Admin requests, file downloads and SSE streams use their
existing explicit cancellation paths.

## Realtime status and recovery

Existing subscription callbacks continue to receive record/application events.
Observe the shared connection separately:

```dart
final stopObserving = client.realtime.onStatus((status) {
  print(status.state);
  if (status.error != null) print(status.error);
});
await client.realtime.subscribe('notes/*', (RealtimeEvent event) {
  print(event.record);
});
// stopObserving() removes the observer without unsubscribing records.
```

`subscribeMany(topics, listener)` registers a group with one server replacement
and returns one disposer for the group. During reconnect, an added group waits
for existing subscriptions to be restored before requesting admission.

Concurrent `subscribe` calls run in call order. Calls that queue behind an
in-flight subscription share one server replacement, so N concurrent calls cost
at most two replacements after the connection is up rather than N. The first
connection handshake installs only the first call's topics. If a shared
replacement fails, the server keeps its previous list and each queued call is
retried alone, so only the call whose topic was denied fails.

`onStatus` immediately delivers an immutable `RealtimeStatus` snapshot;
`realtime.status` reads the current snapshot. `RealtimeState` distinguishes
connecting, connected, reconnecting and stopped. `RealtimeStopReason` distinguishes
terminal failure, exhausted retry budget, unsubscribe and explicit reset (the
initial stopped snapshot has no reason). Notices include the attempt and exact
string cursor. Recoverable errors report the next attempt; repeated empty
sessions consume the retry budget even after handshakes. Delivery to a subscribed
topic resets the budget, and so does a connected session that lasted at least
`healthySession` (30 seconds by default), so the server closing a quiet stream at
the end of its 30-minute lifetime never uses up the budget. `records(name).events()`
follows the same rule and also resets its budget on each advancing cursor frame.
Terminal `PB_ERROR`/HTTP errors (status 400, 401, 403, 410 or 413) retain their
code, including `cursor_expired`, `invalid_cursor` and `request_too_large` (a
subscription replacement body over 128 KiB), and stop retries. Initial readiness
still rejects.

Event callback throws and failed Futures report `RealtimeErrorSource.listener`
with the original subscription/application topic, leaving other listeners and
the connection intact. Observer errors are isolated without recursive notices.
Async consumers are not awaited; serialize application work if order matters.

If an observer changes lifecycle state synchronously, the new snapshot supersedes
any older snapshot still being delivered to other observers. Reset or stop from
a reconnect notice skips the backoff even when cancellation precedes the wait.

Unsubscribe/resubscribe preserves the numeric replay cursor. The cursor belongs to
the principal that received it: a token refresh for the same user (same
`auth.record.id`) keeps it, while signing in as another user, signing out to a
guest, or saving a token without a user record starts the next stream without
`Last-Event-ID`. After expired history,
`await client.realtime.resetCursor()` stops all subscriptions and discards the
cursor; reconcile current data and subscribe again explicitly. Reset does not
fetch a snapshot or recover expired events. Reconciliation with concurrent writes
belongs to the application. Observers stay registered across reset. Repeated
checkpoint IDs never suppress overlapping topic deliveries.

## Generated record classes

`pgbase schema types --lang dart --out lib/pgbase_types.dart` writes one class per collection, view and auth realm profile from the live schema (or from an exported document with `--schema FILE`). Record classes decode the exact JSON the SDK returns, and create classes encode their values with the server's wire types:

```dart
import 'pgbase_types.dart';

final posts = client.records(PostsRecord.collection);
final post = PostsRecord.fromJson(await posts.get(id));
print(post.price.value); // ExactDecimal, never a double
await posts.create(
  PostsCreate(title: 'Hello', price: ExactDecimal('9.99')).toJson(),
  'create-post-0001',
);
final profile = MembersProfile.fromJson(
  await client.realm(MembersProfile.realm).profile());
```

`bigint` values are `BigInt`, `numeric` values `ExactDecimal`, timestamps `DateTime` and relations record IDs. Fields that are not required, and hidden fields, are nullable. A value of the wrong shape throws `PgBaseProtocolError`, and `raw` keeps the complete response, including `expand`. Optional create values left null are omitted from the request body. The generated file imports `package:pgbase/pgbase.dart` with the `pgb` prefix, so its helper names never clash with yours.

## Signup profiles

```dart
await client.realm('members').register('person@example.com', 'password',
  profile: JsonObject({'displayName': const JsonString('Person')}),
  fields: 'id,email');
await client.oauthComplete('github', state, code,
  profile: JsonObject({'displayName': const JsonString('Person')}));
```

The optional `JsonObject profile` maps to the body's custom `fields` object,
preserving exact `JsonNumber` values. The existing named `String fields` remains
response projection. `oauthCompleteFromUri` and `oauthWithBrowser` also forward
profile input, including explicit-realm helpers. Existing cancellation arguments
are unchanged. The server validates schema fields and create rules only when
creating a new account; required custom fields still apply to omitted input.
Nonempty profiles on existing OAuth login/link are rejected, not merged into an
existing account. Session responses stay unchanged; read custom attributes with
the realm's `profile()` method.

`oauthWithBrowser` sends `requireCodeVerifier: true` and completes with the
returned `codeVerifier`, so a leaked callback URL alone cannot finish the flow.
Redirect flows opt in with `oauthStart(..., requireCodeVerifier: true)` (also
`oauthLink` and `oauthStartAndOpen`), keep `codeVerifier` across the redirect
themselves, and pass it as `oauthComplete(..., codeVerifier: verifier)` or
`oauthCompleteFromUri(..., codeVerifier: verifier)`. Servers before v0.5.0
reject the opt-in with 400. `oauthUnlink(provider)` removes a linked provider
from the signed-in user, and `avatar()` returns that user's stored OAuth avatar
bytes. The administrator client's `jobRuns(id, cursor:, limit:)` pages one job's
run history newest first; the route is absent (404) when no job worker runs.

Use the explicit auth realm to discover methods and refresh a session:

```dart
final members = client.realm('members');
final methods = await members.methods();
if (methods.otpEnabled) await members.requestOtp('person@example.com');
final refreshed = await members.refresh(); // AuthStore now holds refreshed.token
```

Refresh tokens are single-use. The SDK writes a replacement only after it has
validated the complete response. If a refresh response is lost after the server
rotates the token, the old token may already be invalid and the replacement
cannot be recovered; clear local auth and have the user sign in again instead
of retrying with the old token.

See `../../../docs/dart-sdk.md` for examples and test commands.


Native `records.events()` emits change metadata (record ID, operation, version),
not record data. Its legacy `fields` option is deprecated; nonempty projections
reject locally before HTTP. Use shared `realtime.subscribe()` topics for filtered
or projected record payloads.

Logout waits for an already pending refresh, then revokes its replacement token.
A newer explicit sign-in remains active. Do not retry an uncertain refresh with
its old single-use token.

`AuthRealm.refresh(fields: ...)` rejects nonempty projections locally before a
request can rotate the token. Refresh requires the complete `UserSession` return
contract; omit `fields`. Malformed optional session values report
`PgBaseProtocolError`.
