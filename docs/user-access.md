# Public users and owner-only records

This feature is in the source after v0.1.0. The published v0.1.0 image does not contain these endpoints. Build the current source using the [development instructions](deployment.md), or use a later release that explicitly includes them. Existing installations must follow the migration 9→11 procedure in [upgrades](upgrades.md).

## Enable a collection

Set `PGBASE_USER_REGISTRATION=true` before starting the server. For Compose, add it to `deployments/.env` and recreate the pgBase service. The default is `false`; disabling registration leaves existing users able to log in.

Follow the [quickstart](quickstart.md) to create a scalar `notes` collection with a text `title` field and obtain the administrator cookie and protected request headers. Before cleaning up those request files, enable owner access:

```sh
curl --fail-with-body --request PUT \
  --cookie "$pgbase_request_dir/cookies" \
  --header "@$pgbase_request_dir/request.headers" \
  --data '{"enabled":true}' \
  http://127.0.0.1:8090/api/admin/collections/notes/user-access
```

`GET` on the same URL reads the setting. `PUT {"enabled":false}` blocks subsequent user operations. Both routes require an administrator session; mutation uses the existing Origin and CSRF requirements.

The native `PUT /api/admin/collections/{collection}/rules` accepts typed rules and
`{"op":"expression","expression":"title = 'published'"}` together in its
`rules` object. All five actions are parsed and validated before one policy
write, so owner rules can be saved alongside expressions without a compatibility
request or a second restoration write. The response contains the compiled AST
and its `expression` source. The explicit `binding` selects scalar or catalog
semantics; the source text is metadata. Historical stored `pocketbase` source keys remain
readable. See [backend redesign](backend-redesign.md) for the full request and
the remaining redesign scope.

Declarative views inherit both the access gate and record rules from their source collection. Their `GET` policy endpoints return those effective source settings; `PUT` on either view policy endpoint returns `403 access_denied` without changing the view or source. Follow the source link in the view's Rules screen to edit the shared policy. SQL views retain their own access gate and rules.

The setting defaults to disabled. It is a stored opt-in; the collection's typed action rules still decide each public operation. Relations do not block public access. Instead, every relation path is checked against the target collection's own view rule for the same caller: a hidden target's ID is returned as `null` (or omitted from a multiple relation), filters and sorts through a relation path treat it as absent, expansion skips it, reverse `<collection>_via_<field>` paths apply the source's rule, and a create or update that points a relation at a target the caller cannot view fails as not found. Administrator record operations retain their existing behavior.

Authorized auth-record list, get, update, and profile responses apply the same target visibility rule before projecting relation IDs. Auth collection targets use their current `viewRule`; base collection targets use their current access gate and view policy. A target auth rule sees the requesting user's own auth record, even when the target belongs to another auth collection. Root record and manage rules are evaluated against complete internal data before response fields are redacted. Trusted administrator record APIs preserve their full relation projection.

Realtime replay preserves the event's historical field values while applying current target visibility to each relation. For non-administrator subscribers an event is replayed only when the current list and view rules pass for both the event snapshot and the current row (the snapshot alone once the row is deleted), so a historical version that failed the rules when it was written is never exposed because the row passes them today. New event envelopes retain stable internal relation identities for that check. For non-administrator subscribers, historical envelopes that lack this metadata return `null` for a single relation and an empty array for a multiple relation. This also applies if a field has been replaced or its relation target/cardinality has changed. A deleted target's reused public ID cannot make the old relationship visible again. Policy or database errors fail the replay batch without advancing its cursor.

## Register, log in, and use records

Use a separate directory for public-user credentials. Write your email and password to `credentials.json` with an editor, using this shape: `{"email":"alice@example.com","password":"your-own-long-passphrase"}`. Passwords must contain 12–1024 bytes.

```sh
umask 077
pgbase_user_dir="$(mktemp -d)"
${EDITOR:-vi} "$pgbase_user_dir/credentials.json"
curl --fail-with-body \
  --header 'Content-Type: application/json' \
  --data-binary "@$pgbase_user_dir/credentials.json" \
  --output "$pgbase_user_dir/session.json" \
  http://127.0.0.1:8090/api/v1/auth/register
jq --exit-status --raw-output \
  '["Content-Type: application/json", "Authorization: Bearer " + .token][]' \
  "$pgbase_user_dir/session.json" > "$pgbase_user_dir/headers"

curl --fail-with-body --header "@$pgbase_user_dir/headers" \
  --header 'Idempotency-Key: first-note-00001' \
  --data '{"title":"my private note"}' \
  --dump-header "$pgbase_user_dir/record.headers" \
  --output "$pgbase_user_dir/record.json" \
  http://127.0.0.1:8090/api/v1/user/collections/notes/records

curl --fail-with-body --header "@$pgbase_user_dir/headers" \
  http://127.0.0.1:8090/api/v1/user/collections/notes/records
```

Registration returns HTTP 201 with `{token,user:{id,email,createdAt},expiresAt}`. Log in later by sending the same credentials shape to `POST /api/v1/auth/login`; it returns HTTP 200 with a new session. Sessions last 24 hours. Store the token as a credential. The database stores only its keyed hash, and session inspection does not echo it. Named realm sessions can be refreshed before expiry: refresh rotates the opaque token in the same revocable session row and renews its 24-hour sliding expiry. It has no absolute lifetime. Save the returned replacement before discarding it; if its response is lost, do not retry the old bearer token—clear it and sign in again.

| Operation | Method and path | Contract |
| --- | --- | --- |
| Inspect session | `GET /api/v1/auth/session` | Bearer token; user and expiry |
| Refresh a realm session | `POST /api/v1/auth/{authCollection}/refresh` | Bearer token; atomically replaces it and renews the sliding 24-hour expiry |
| Discover realm methods | `GET /api/v1/auth/{authCollection}/methods` | Public password/OTP/MFA flags and enabled OAuth provider names only |
| Log out | `POST /api/v1/auth/logout` | Bearer token; 204, token revoked |
| Change password | `POST /api/v1/auth/change-password` | Current password required; 204, all sessions revoked; [details](user-management.md) |
| List / create | `GET` / `POST /api/v1/user/collections/{collection}/records` | Own records only |
| Read / update / delete | `GET` / `PATCH` / `DELETE /api/v1/user/collections/{collection}/records/{id}` | Own record only; send its current `If-Match` ETag for conditional updates/deletes |

Read the record's `id` from the create response and its `ETag` from the response headers. A PATCH sends a partial record JSON object and that ETag; save the new ETag before another mutation. DELETE uses the latest ETag. Omitting `If-Match` retains the existing last-write-wins compatibility behavior; clients should send it to detect stale updates. Create retries may reuse `Idempotency-Key` (16–128 bytes) with the same request. The key is scoped to the signed-in user and collection, and replay still checks current access. Anonymous creates on `/api/v1/public/collections/...` have no user to scope to: every anonymous caller shares one key namespace per collection. An anonymous client must therefore send an unguessable random key (for example `crypto.randomUUID()`), never one derived from data another client could know such as a cart id. For 24 hours another anonymous caller that sends the same key with a byte-identical body receives the original record as a replay, and one that sends it with a different body gets `409 idempotency_conflict`. Listing retains the existing filter, sort and cursor contract; a cursor cannot be reused by another user.

Register a second email in a separate protected directory and list `notes` using its token. Its list will be empty. Direct GET/PATCH/DELETE of the first user's record returns the same 404 as a missing record. Each user can create and manage their own records. There is no client-settable owner field, and existing administrator-created records remain unowned and invisible through this namespace.

```sh
curl --fail-with-body --request POST --header "@$pgbase_user_dir/headers" \
  http://127.0.0.1:8090/api/v1/auth/logout
rm -f "$pgbase_user_dir/credentials.json" "$pgbase_user_dir/session.json" \
  "$pgbase_user_dir/headers" "$pgbase_user_dir/record.headers" "$pgbase_user_dir/record.json"
rmdir "$pgbase_user_dir"
unset pgbase_user_dir
```

## Current boundaries

Administrator cookies do not authenticate public-user routes. Public Bearer tokens do not authenticate administrator routes. Credential and authenticated user responses use `Cache-Control: no-store`. Browser applications use the configured CORS origins and Bearer headers.

Unknown accounts and wrong passwords both return 401. Login limiting is shared in PostgreSQL: five account failures or twenty network failures trigger a 15-minute block. Correct credentials remain blocked during that interval; successful login does not erase prior failures. Registration has its own network limit. A 429 response includes `Retry-After`; bounded concurrent admission can also return 429.

Project users, configurable auth collections, password/OAuth/OTP/MFA flows, password reset, verification, relation-aware access, files, realtime and local client SDKs are implemented in the current source. Their PocketBase wire compatibility remains intentionally incomplete; see the [detailed parity audit](pocketbase-parity-detailed-audit-2026-09-10.md).

Backups must include `pgbase_meta` along with application schemas. The PostgreSQL 16/17/18 restore drill exercises restored users, sessions, ownership and cross-user isolation. Keep the same token secret when restoring an installation if existing sessions must remain usable.
