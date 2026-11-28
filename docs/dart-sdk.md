# Dart SDK

`sdk/dart` is PgBase's local Dart and Flutter HTTP client. It uses the same
versioned API routes and error envelope as the TypeScript SDK; it is not a
PocketBase-Dart-SDK compatibility layer and has no public package release.

## User client

```dart
final client = PgBaseClient(Uri.parse('http://127.0.0.1:8091/'));
final session = await client.login('person@example.test', 'password');
final created = await client.records('notes').createWithEtag(
  JsonObject({'title': const JsonString('write once')}),
  'create-note-0001',
);
await client.records('notes').updateWithEtag(
  (created.record['id'] as JsonString).value,
  JsonObject({'title': const JsonString('updated')}),
  created.etag!,
);
```

Use `createWithEtag` and `updateWithEtag` to check `enrichmentFailed`. If it is
true, the write committed and `record` contains only `id`. Save the returned
ETag and refetch that ID to recover the fields. The body-only `create` and
`update` methods return the response body directly, including an ID-only body
when enrichment fails.

The default `AuthStore` is memory only. Supply an application-owned
`AuthStorage` only when its implementation is appropriate for that platform
(for example, a secure mobile key store). Login, MFA and OTP completion use an
auth generation guard; logout, password change and email confirmation clear the
token locally even if their request fails. PgBase remains the authority for
revocation and expiry. `client.realm(name).refresh()` rotates a live ordinary realm
session and stores the validated replacement only after a complete response. Refresh
uses a 24-hour sliding expiry with no absolute lifetime. If its response may have
been lost, clear the old token and require a new login rather than retrying it.

`PgBaseAdminClient` is separate. It accepts a cookie-capable `package:http`
client for its target platform and keeps only the CSRF token in memory. It never
reads a public-user `AuthStore`; same-origin browser administration and native
cookie configuration are the embedding application's responsibility. For a
same-origin web app construct it with `BrowserClient()` and
`sendOriginHeader: false`: the browser supplies its own Origin and cookie
policy. Cross-origin administrator cookies are outside this SDK's supported
scope; do not use a bearer token as a substitute.

## Exact values and cancellation

Use `JsonObject`/`JsonArray`/`JsonNumber` for arbitrary JSONB when number text
must survive exactly. `bigint` and `numeric` record fields are PgBase decimal
strings; use `ExactDecimal` rather than `double`. `PgBaseUuid` validates the
canonical UUID form. Record create requires an idempotency key, updates and
deletes require a strong ETag, and `CancellationToken` maps to `package:http`
abortable requests.

Record event delivery IDs are decimal strings. The SDK reconnects with
`Last-Event-ID`, includes cursor frames in its saved position, deduplicates event
UUIDs, and surfaces an expired replay cursor as the server's HTTP error so the
application can reload records.

`records(name).iterate()` reads 200-row cursor pages, the server's maximum,
unless `Query.limit` sets another size; the server may still shorten a page
that would exceed its response budget. Concurrent `realtime.subscribe` calls
queued behind an in-flight one share one subscription replacement request. If
that shared request fails, each call is retried alone, so only the denied call
fails.

`client.records(name, scope: RecordScope.public)` uses the anonymous
`/api/v1/public/collections/...` routes without the bearer, for a signed-out
visitor reading or writing a collection that opted in to anonymous access;
`batch`, `batchRequests`, `batchHttpRequests` and `batchMultipart` take the same
`scope`. Record event streams stay user-only; guests use `realtime.subscribe`.

`records(name).get(id, expand: 'author')` and `getWithEtag` embed relations on a
single-record read the same way `Query.expand` does for `list` and `iterate`.

`Files.download` returns the authenticated file bytes after a caller obtains a
download token with `mintDownloadToken`; `downloadUri` remains available for
platform-native download handling.

## Local verification

The package is deliberately `publish_to: none`; Dart 3.13 has no `pub pack`
command. Verify the local consumer instead:

```sh
export PGBASE_DART="${PGBASE_DART:-dart}"
(cd sdk/dart && "$PGBASE_DART" pub get && "$PGBASE_DART" analyze && "$PGBASE_DART" test)
(cd sdk/dart/example/dart_cli && "$PGBASE_DART" pub get && "$PGBASE_DART" analyze)
```

Run the Flutter widget example with the task-local Flutter runtime in the N7
worktree. Neither command publishes a package.
