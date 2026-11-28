# Deployment

For a single-instance Dokploy deployment with PostgreSQL and persistent local files, follow the [Dokploy guide](dokploy.md).

Validate every pgBase release in a staging copy, keep a current backup, and expect configuration, API, and migration procedures to change during v0.x.

`PGBASE_TRUSTED_PROXIES` seeds the trusted proxy list when the runtime settings document is first created. Saved runtime settings take precedence on later starts, including an intentionally empty list.

## Database and instance topology

One pgBase project owns one PostgreSQL database. That database contains the `pgbase_meta` system/catalog schema, the `app` collection schema, and the `pgbase_relation` schema used by ordered multiple-relation edge tables and their constraint functions. Do not share one database between unrelated projects or manage pgBase-owned objects outside pgBase.

Multiple pgBase instances for the same project may share the database. They must use the same `PGBASE_TOKEN_SECRET`, `PGBASE_PUBLIC_URL`, trusted proxy policy, and administrator-facing origin policy. Schema changes are serialized in PostgreSQL and other instances synchronize through PostgreSQL `LISTEN`; readiness is false while an instance cannot synchronize.

For multiplex realtime, configure load-balancer affinity so `GET /api/realtime` and later `POST /api/realtime` calls for the same client reach the same instance. Validate the rule against two live instances by opening a stream through the load balancer, reading the `PB_CONNECT` client ID, and sending subscription replacements with that ID while the stream stays open. Replacements must return 204 consistently. A 404 `realtime_client_not_found` for an active ID indicates that the request reached another instance. Configure affinity for every SDK transport in use and preserve SSE streaming. Application-topic broadcasts reach subscribers connected to the publishing instance.

Running instances check the shared runtime settings revision each second and apply newer settings after a successful refresh. Age-based request-log cleanup checks its settings revision in PostgreSQL before deleting rows. During a rolling upgrade to a build with this check, keep the existing retention period until every replica runs the new build. A replica running an older build can still delete logs using its previous retention period.

The official nonroot distroless runtime includes version-matched PostgreSQL 16/17/18 backup clients and their shared libraries. Managed backup create/restore works with a read-only runtime root when the private backup volume, file store and `/tmp` are writable by UID/GID 65532. Provision durable backup capacity for archives and restore staging; the development Compose `/tmp` limit is not a backup repository. See [backup runtime requirements](backup-s3.md).

## Required production sequence

Production migration application is explicit. `PGBASE_AUTO_MIGRATE` defaults to `false`; keep it false or unset outside the bundled development Compose stack.

For each deployment:

1. Back up `pgbase_meta`, `app`, and `pgbase_relation` together as described in [Backup and restore](backup-restore.md). Drain old writers before a release that introduces or changes record-operation or relation artifacts; mixed old/new writers can bypass revision, audit, outbox, relation-locking, or logical delete-action invariants.
2. Run the new release's `pgbase migrate status` against the target database.
3. Run the new release's `pgbase migrate up` exactly once. The migration runner serializes concurrent attempts, but one nominated migration job is easier to operate.
4. Run `pgbase migrate status` again and require `current` to equal `latest` with `dirty=false`.
5. Start or roll out `pgbase serve` instances.
6. Require `/health/ready` to return HTTP 200 before adding each instance to load balancing.

If the release declares a single optional compatibility migration, replace step 3 with the checksum-pinned `pgbase migrate up --through TARGET_VERSION` job and retain its JSON receipt. Follow the [P0 -> M -> F procedure and rollback matrix](upgrades.md#one-migration-compatibility-rollout); the ordinary `migrate up` sequence is not a substitute for that release gate.

The bundled Compose stack is for development and has `PGBASE_AUTO_MIGRATE=true`. Its PostgreSQL user is created through the official image's `POSTGRES_USER`, which makes it a superuser, so `pgbase doctor` shows the `database_role_superuser` warning there. Production deployments should use a non-superuser owner role as described under [External PostgreSQL](#external-postgresql). If a backup S3 endpoint uses plain `http://` to anything other than a loopback or private IP literal, `pgbase doctor` and the server log also warn that credentials and archives travel unencrypted (see [S3 backups](backup-s3.md#plain-http-endpoints)). To exercise an explicit migration with that image, start PostgreSQL first and override the setting for the one-off command:

```console
docker compose --env-file deployments/.env -f deployments/docker-compose.yml up -d postgres --wait
docker compose --env-file deployments/.env -f deployments/docker-compose.yml run --rm -e PGBASE_AUTO_MIGRATE=false pgbase migrate status
docker compose --env-file deployments/.env -f deployments/docker-compose.yml run --rm -e PGBASE_AUTO_MIGRATE=false pgbase migrate up
```

Do not use `docker compose ... up pgbase` as a production migration job unless the Compose service is overridden to `PGBASE_AUTO_MIGRATE=false`.

## Release image verification

Deploy immutable `image@sha256:...` references rather than relying on a mutable tag.

A release tag runs a tag/version preflight first. Only after it accepts the tag does the workflow build and push exactly one candidate image, and that candidate's digest is the sole input to the five release gates: backend, frontend, Docker E2E, security scanning, and the backup/restore drill. The E2E and restore gates refuse to start without a digest-pinned candidate and have no source-build or local-tag fallback, and security scans the same digest instead of building its own audit image. Promotion adds tags to that verified digest and never rebuilds. The promoted release digest is therefore the artifact that passed the gates.

Publication fails closed unless the triggering tag is protected. Restrict creation of `refs/tags/v*` to the release owner and prevent updates and deletion of existing release tags. Protect the default branch with pull requests and the five routine CI checks. The `release-publish` environment permits only release tags and the protected default branch used by historical phase dispatch. The workflow limits registry write permission to the candidate and promotion jobs; signing secrets exist only in the candidate job, while promotion receives registry credentials but no signing key.

For this private, personal GitHub Pro repository, creating an owner-only protected release tag is the owner's approval to run the complete release pipeline. This is a single-owner release policy, not independent two-person approval. GitHub does not offer required environment reviewers for private Pro repositories. If independent approval becomes a requirement, use a supported environment approval service or plan before publishing; an ordinary environment without required reviewers does not provide that property.

The candidate is built for `linux/amd64` only. There is no multi-architecture release image; running pgBase on another architecture means building from source and validating it yourself.

The private release uses key-backed Cosign attestations for provenance and SPDX SBOMs. The encrypted private key and its password are `COSIGN_PRIVATE_KEY` and `COSIGN_PASSWORD` secrets in `release-publish`; only the public key, `.github/cosign.pub`, is committed. Neither private repository metadata nor signatures are submitted to public Fulcio/Rekor services. The GHCR package and its attached attestations must remain private.

Before any gate consumes the digest, the workflow retrieves and verifies both signed attestations from that exact registry digest and checks their source and predicate bindings. Consumers must obtain the public key through a trusted channel, rather than accepting a replacement key supplied alongside an untrusted image. The initial public-key file SHA-256 is `11d76bbe37cb662c446d9a9b2eff9cd3826bd5afe64dfdf61e4adff798052f7a`.

These signatures establish that the holder of the release key made the provenance claims. They are not GitHub-issued keyless identities and do not provide a public transparency timestamp. Protect the signing environment and workflow changes accordingly. Keep an encrypted key backup and its password outside source control with access restricted to the release owner; rotate the trusted key and document the affected releases if it is compromised.

Use Cosign v3.1.2 and the trusted public key to verify a release from the personal repository namespace:

```console
cosign verify-attestation --key .github/cosign.pub --insecure-ignore-tlog \
  --type slsaprovenance1 ghcr.io/yakisoba0728/pgbase@sha256:...
cosign verify-attestation --key .github/cosign.pub --insecure-ignore-tlog \
  --type spdxjson ghcr.io/yakisoba0728/pgbase@sha256:...
```

`--insecure-ignore-tlog` disables only the transparency-log requirement; public-key signature and image-subject verification remain required. Inspect the verified provenance's repository, source commit and version against the release you selected. The workflow's `verify-release-attestation.sh` helper additionally requires exact equality with the predicate produced by that build. Retain the decoded statements and digest with the deployment record. GitHub artifact-attestation APIs are not used by this private Pro release path.

### Historical rollout-phase images

Migration rollouts use the immutable source commits in
`deployments/release-phases.json`, not a current binary with a version constant
overridden. Dispatch the **Release phase image gate** workflow with the exact
`rollout` and `phase`. It resolves exactly one manifest entry, builds that
commit's real `cmd/pgbase` binary with Go 1.27.4, and copies only that binary and
the pinned CA bundle into the current hardened distroless runtime. The candidate
is built and pushed once as `linux/amd64`; its digest is then passed unchanged to
the backend, frontend, E2E, security, and backup/restore gates. This workflow
does not promote a tag.

In addition to the ordinary provenance and SPDX 2.3 SBOM, the phase workflow
publishes and verifies a custom predicate that binds the candidate to the
rollout, phase, source repository and commit, packaging-workflow commit,
canonical version, and raw binary SHA-256. Retain that verification evidence
with the deployment record. The manifest's `operator` and audit-only
`predecessor` entries are built by the backend process gate but cannot be
selected as deployable phases by this workflow.

### Release tag policy

| Release tag | Immutable exact tag | Moving channel tag | Untouched |
| --- | --- | --- | --- |
| `vMAJOR.MINOR.PATCH` | created when absent, no-op when it already points at the candidate digest | `latest` | `alpha`, `beta`, `rc` |
| `vMAJOR.MINOR.PATCH-alpha.N` | same | `alpha` | `latest`, `beta`, `rc` |
| `vMAJOR.MINOR.PATCH-beta.N` | same | `beta` | `latest`, `alpha`, `rc` |
| `vMAJOR.MINOR.PATCH-rc.N` | same | `rc` | `latest`, `alpha`, `beta` |
| anything else, including build metadata and unsupported channels | rejected in preflight | none | all |

Only a stable SemVer release moves `latest`. Each channel has its own promotion concurrency group, and the promotion reads the current channel image's `org.opencontainers.image.version` label before it mutates either tag. The candidate must be strictly newer within that same channel; an older version, an equal version at another digest, a malformed/cross-channel label, or an unreadable label fails before every registry mutation. Numeric SemVer components and prerelease ordinals are compared as canonical decimal strings rather than machine integers, so their length is not bounded by shell arithmetic.

The final runtime image carries the canonical release version in both the binary and its OCI version label. The exact version tag's registry state is read back before any channel is touched; if it already points at a different digest the whole promotion fails without mutating a channel, and the exact tag is never force-retagged. After promotion, both the exact tag and channel are read back for the candidate digest and version label. Promotion deletes no tags, and the before/after digest and version evidence is retained as a build artifact.

If promotion created the exact version tag and failed before updating the moving channel, rerun only the failed jobs of that workflow. That attempt receives the original verified candidate digest from the completed build and gate jobs. Rerunning every job builds a new digest and will fail the exact-tag check. Keep the exact tag and use the original successful build and gate records when investigating a failed promotion.

An older channel created before OCI version labels were added fails closed. For a one-time migration only, set the repository variable `PGBASE_RELEASE_CHANNEL_BOOTSTRAP_VERSION` to the channel's current canonical exact version (for example `v1.2.2`) before releasing a strictly newer version. Promotion proceeds only when that immutable exact tag exists and has exactly the channel's current digest. Remove the variable immediately after the successful promotion; never use it to guess a missing version or bypass a missing exact tag.

## Configuration

The production binary reads configuration from environment variables. A rejected value makes `serve`, `migrate`, `doctor`, `admin`, `backup` and the other database commands exit 2 with `pgbase: invalid configuration: <cause>` on stderr, where the cause names the variable (for example `PGBASE_STOP_GRACE_PERIOD: must be at least PGBASE_SHUTDOWN_TIMEOUT plus 5s`) and never repeats database credentials. `pgbase doctor` reports the same cause in its `configuration_invalid` finding.

| Variable | Requirement and behavior |
| --- | --- |
| `PGBASE_DATABASE_URL` | Required `postgres://` or `postgresql://` URL. Every remote primary and fallback target must use encrypted certificate and hostname verification (`sslmode=verify-full`). Without `sslrootcert`, the server and the backup clients verify against the system trust store; add `sslrootcert=/path/to/ca.crt` for a private CA. Local loopback and Unix-socket targets may use plaintext. |
| `PGBASE_ALLOW_INSECURE_DATABASE` | Boolean; default `false`. Explicit development-only escape hatch for a non-loopback database without verified TLS. The bundled Compose profile sets it only for PostgreSQL on its private development network; never enable it for a production or otherwise untrusted network. |
| `PGBASE_TOKEN_SECRET` | Required base64 text decoding to at least 32 bytes. All instances must share it. |
| `PGBASE_RUNTIME_SETTINGS_ENCRYPTION_KEY` | Optional base64 key of at least 32 bytes for the persisted runtime-settings document. When omitted, PgBase derives that encryption key from `PGBASE_TOKEN_SECRET`. |
| `PGBASE_RUNTIME_SETTINGS_ENCRYPTION_ENV` | Optional name of the environment variable that supplies the runtime-settings encryption key. Its selected value is required and base64-decoded; use `pgbase serve --encryption-env NAME` to select it for one serve invocation. |
| `PGBASE_SETUP_TOKEN` | Set to an unguessable valid UTF-8 value of at least 32 characters and no more than 1,024 bytes before first-administrator setup. The upper bound guarantees the configured credential fits the setup API's request budget. |
| `PGBASE_METRICS_TOKEN` | Optional bearer-token-safe secret of 32–256 bytes. When set, enables `GET /metrics`; when empty, the route does not exist. Use a distinct secret per monitoring trust boundary. |
| `PGBASE_HTTP_ADDRESS` | Listener address; default `127.0.0.1:8090`. A reverse-proxy deployment may bind a private or wildcard backend address explicitly. |
| `PGBASE_PUBLIC_DIR` | Optional absolute directory of a user static site. PgBase resolves it at startup and refuses a missing, non-directory, or unresolved path. A file whose name ends in a bundler content hash (`app-01234567.js`, `index-BxQ3k9aZ.css`, `app.a1b2c3d4.js`) is served with `Cache-Control: public, max-age=31536000, immutable`. Only the segment after the last `-` or `.` of the name counts as the hash, and it must be at least eight characters with a digit or a lowercase-to-uppercase letter change, so names such as `hero-image-v2.webp`, `team-photo-2024.jpg` or `android-chrome-192x192.png` are not treated as hashed. Every other file, and every `.html`, `.htm`, `.json`, `.xml`, `.txt` or `.webmanifest` file, gets `no-cache`. |
| `PGBASE_PUBLIC_SPA_FALLBACK` | Boolean; default `false`. When enabled with `PGBASE_PUBLIC_DIR`, navigation-shaped missing paths serve `index.html`; missing asset-shaped paths remain 404. `/api`, `/admin`, health, metrics, and registered custom routes keep precedence. |
| `PGBASE_PUBLIC_URL` | Exact external `http` or `https` origin, with no path, query, fragment, credentials, or wildcard. Plain HTTP is accepted only for loopback hosts; use HTTPS for every non-loopback public URL. The host is compared case-insensitively and a default port (`:443` for HTTPS, `:80` for HTTP) is dropped, as browsers do. Set it in production. |
| `PGBASE_AUTO_MIGRATE` | Boolean; default `false`. Use `true` only for the bundled development Compose path. |
| `PGBASE_TRUSTED_PROXIES` | Comma-separated, masked CIDR prefixes for proxies allowed to supply forwarded scheme/address data. Empty by default. |
| `PGBASE_CORS_ALLOWED_ORIGINS` | Comma-separated exact `http`/`https` origins, stored with a lowercase host and without a default port so they match the browser's `Origin`. Wildcards are rejected. Leave empty for same-origin administration. |
| `PGBASE_ADMIN_SESSION_TTL` | Go duration; positive and no greater than `12h`; default `12h`. |
| `PGBASE_STATEMENT_TIMEOUT` | Go duration; default `5s`. Applies to ordinary request and diagnostic SQL. System migrations and approved collection DDL disable this statement limit locally so large schema work can finish; they retain a 5-second lock-acquisition timeout and remain cancelable through the command/request context. |
| `PGBASE_SCHEMA_APPLY_TIMEOUT` | Go duration; default `10m`. Bounds the administrator schema-apply HTTP route without widening ordinary request deadlines. |
| `PGBASE_SHUTDOWN_TIMEOUT` | Go duration; default `15s`. |
| `PGBASE_REALTIME_OUTBOX_RETENTION` | Go duration; default `168h` (7 days), minimum `24h`. How long a delivered record mutation event stays in `pgbase_meta.record_outbox` before the realtime worker prunes it. Pending and dead deliveries are never pruned. See [Realtime](realtime.md#outbox-retention). |
| `PGBASE_STOP_GRACE_PERIOD` | Compose stop grace Go duration; default `20s`. When set, it must be at least `PGBASE_SHUTDOWN_TIMEOUT + 5s`; pgBase refuses startup when the margin is smaller. |
| `PGBASE_SQL_CONSOLE_COMPILER_URL`, `PGBASE_SQL_CONSOLE_READ_URL`, `PGBASE_SQL_CONSOLE_WRITER_URL` | Unset by default, which leaves the administrator SQL console off (its routes return 404). Set all three to enable the read-only console; setting only some is a startup error. See [Administrator SQL console](#administrator-sql-console). |

Never put secret values in command arguments, source control, images, support bundles, or logs. Supply them through a secret manager or protected environment injection. The JSON logger redacts known credentials, but redaction is not a substitute for avoiding secret-bearing log messages.

### Bundled development Compose resource ceilings

The bundled development profile applies ordinary Compose service-level `cpus`, `mem_limit`, and `pids_limit` bounds rather than the optional Swarm `deploy` section. It defaults both pgBase and PostgreSQL to 2 CPUs, 1 GiB of memory, and 256 PIDs. Override them with `PGBASE_APP_CPUS`, `PGBASE_APP_MEMORY_LIMIT`, `PGBASE_APP_PIDS_LIMIT`, `PGBASE_POSTGRES_CPUS`, `PGBASE_POSTGRES_MEMORY_LIMIT`, and `PGBASE_POSTGRES_PIDS_LIMIT` after measuring the local workload. These defaults are containment ceilings for the development stack, not production sizing guidance; set and validate production limits in the target orchestrator.

## Administrator SQL console

The SQL console is off unless the three `PGBASE_SQL_CONSOLE_*_URL` variables are all set. Each URL must log in as its own dedicated PostgreSQL role, distinct from `PGBASE_DATABASE_URL` and from each other, and obeys the same TLS rule as `PGBASE_DATABASE_URL`. The standard binary enables the console read-only: write targets (extension-owned tables the console may change) remain an embedding option (`pgbase.Options.SQLConsole.WriteTargets`). The console runs one administrator-submitted `SELECT` at a time through the read role, with the server's default and maximum timeouts.

At startup pgBase checks each role and refuses to start when a role is a superuser, inherits or is a member of another role, owns any object, can create in any schema, can execute a non-catalog function, or can read or write anything beyond the grants below. Provision the roles as the database owner, with your own passwords and database name:

```sql
create role pgbase_sql_compiler login password '...' noinherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls;
create role pgbase_sql_reader   login password '...' noinherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls;
create role pgbase_sql_writer   login password '...' noinherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls;
revoke all on database pgbase from public;
revoke all on schema app from public;
grant connect, temp on database pgbase to pgbase_sql_compiler;
grant connect on database pgbase to pgbase_sql_reader, pgbase_sql_writer;
grant usage on schema app to pgbase_sql_compiler, pgbase_sql_reader, pgbase_sql_writer;
grant usage on schema pgbase_meta to pgbase_sql_writer;
-- Once per collection table: its id, created_at, updated_at and non-password field columns.
grant select (id, created_at, updated_at, title) on app.posts to pgbase_sql_compiler, pgbase_sql_reader, pgbase_sql_writer;
grant insert (execution_id, administrator_id, idempotency_hash, request_hash, row_count, affected_rows, result_bytes, committed_at)
  on pgbase_meta.sql_console_write_receipts to pgbase_sql_writer;
alter role pgbase_sql_reader in database pgbase set default_transaction_read_only = on;
```

Grant `SELECT` on the readable columns of every collection, and on a new collection or field after a schema change, before the console is next restarted; a missing grant fails the startup check. Never grant a password column. Statements see PostgreSQL data directly, so collection access rules do not apply to them: the console is an administrator tool, and its history records who ran what.

The console keeps raw results in process memory for up to five minutes. The cache holds at most 256 completed executions, with estimated result memory limited to 16 MiB per administrator session and 64 MiB per process. If a limit is reached, older results are evicted and polling or idempotent replay returns the durable execution metadata.

## Record mutation safety

Use a new 16–128 character `Idempotency-Key` for each logical record create and keep the same key and JSON body when retrying an unknown response. A successful first execution and replay both return 201 with the original `ETag` and `Location`; `Idempotency-Replayed` distinguishes them. Reusing the key for another body returns 409. Raw keys are not stored, and completed replay state expires after 24 hours; every instance drains expired rows in 256-row `SKIP LOCKED` transactions with a short yield between full batches.

Read one record before editing and send its strong `ETag` in `If-Match` for PATCH or DELETE. A 412 means another committed mutation changed the record; fetch the current representation and require a human/application merge instead of blindly retrying. The bundled administrator UI follows this contract.

Pre-v0.1 `/api/v1` requests without these headers remain a deliberate compatibility path and receive `PgBase-Compatibility`. They do not receive duplicate-create or stale-write protection. Do not use that path for production automation. The standard `Deprecation` response header is reserved for deprecating an API resource itself with an RFC 9745 date and policy link. The outbox created by these mutations is queued transactionally for the leased Realtime worker. Its bounded replay window, per-record ordering, retry/dead-letter behavior, and reconnect contract are documented in [Realtime record events](realtime.md); this is not an exactly-once external-effect or webhook guarantee.

Single relation values are canonical UUID strings or `null`; their bounds are `minSelect` 0 or 1 and `maxSelect` 1. Multiple relation values are ordered, duplicate-free UUID arrays with `maxSelect` from 2 to 1,000 and `minSelect <= maxSelect`. `required` must agree with `minSelect > 0`, `set_null` requires `minSelect=0`, relation defaults are unsupported, and only single relations may be unique. Self relations are supported; automatic single/multiple conversion is not.

`restrict`, `cascade`, and `set_null` are logical delete actions executed inside the same Record Operations transaction. Cascade is resolved to a fixed-point closure; a restrict edge wholly inside that closure does not block deletion, while a restrict source outside it rolls back the request. Each surviving `set_null` record receives one new revision/ETag plus one audit and outbox event; each root/cascade deletion receives an independent tombstone event and has its revision sidecar removed. A delete graph is bounded to depth 32, 10,000 affected records, and 100,000 examined edges; exceeding a bound rolls back the whole mutation. Delete planning requires a Read Committed transaction and acquires the schema version share lock, participating collection advisory locks in UUID order, and then affected record locks in deterministic order to close phantom-write gaps.

Use only the record API or the Record Operations Go seam for record and relation mutation. Direct SQL against `app`, `pgbase_relation`, or record sidecar tables is unsupported: it can bypass target validation and lock ordering, leave ordered edges or logical delete actions inconsistent, and omit revisions, ETags, audit, and outbox artifacts. Physical target foreign keys are a deferred commit-time backstop, not a replacement for the mutation kernel.

## Bounded relation reads

Raw record responses retain relation UUIDs in their stored order. `?expand=` adds selected forward dot paths or `collection_via_field` reverse paths under a sibling `expand` object; expanded targets do not change the root ETag or cursor material. The current hard limits are a 4 KiB expand expression, depth 6, 20 unique nodes, 10,000 fetched rows across the request, 1,000 rows per reverse node, 64 query steps, and a 4 MiB encoded response/page. Exceeding a bound fails with a stable validation response instead of returning an unbounded partial traversal.

The ordinary filter parser is limited to 4 KiB and 100 syntax nodes. Its `~` operator is a field-left, case-sensitive literal substring test for text/editor terminals (`title ~ 'draft'`); it binds the text as a SQL parameter and does not expose SQL `LIKE` wildcards. `:lower ~ 'draft'` lowercases the terminal before the same test. A literal on the left (`'draft notes' ~ title`) tests whether the field's value is a substring of the literal, and a text/editor field on the right (`title ~ subtitle`) is matched as a literal substring too. Other terminal types and null or non-string needles are rejected. Direct single relation ID equality and multiple relation membership are supported; relation-path filters use bounded `EXISTS` semantics and are additionally limited to depth 3 and eight join nodes. Sort accepts at most eight requested keys; relation-path sort is limited to depth 2 and to single-valued paths ending at an indexed or unique scalar field. Because exact policy-aware `NULLS LAST` relation ordering can still require a root-wide join and sort, it is rejected with `relation_sort_budget_exceeded` once the root collection contains more than 100,000 visible rows in the request snapshot; the guard probes at most 100,001 primary-key entries before executing target joins. A root geoPoint `.lat`/`.lon` sort joins nothing, but no index can serve the coordinate expression, so every page sorts the whole collection; it is held to the same 100,000-row cap and answers the same `relation_sort_budget_exceeded`. Its cursors carry the sort values like any root sort. Multiple-relation sort and arbitrary joins are rejected. List page size is capped at 200 records and signed cursors expire after 15 minutes. Cursors are signed, not encrypted. When a sort value could reveal data the response redacts (a relation-path sort, or a bare relation-field sort for any non-administrator principal), `nextCursor` carries only the anchor record id and a keyed digest of its sort values; continuing re-reads the anchor, so a changed or deleted anchor fails with `400 invalid_cursor` and the client restarts from the first page. Such an order accepts only anchor-only cursors; a value cursor answers `400 invalid_cursor`. A relation target the caller cannot view contributes a NULL sort key, exactly like a missing relation, so it sorts last in either direction and only the remaining keys and `id` order those rows: neither a relation-path sort nor a bare relation-field sort reveals how hidden targets order or which rows share one. For a user or anonymous caller, a bare relation-field sort whose target view rule is not `allow` checks each row's target against that rule, so it no longer follows the relation column's index. These are safety ceilings, not capacity or latency guarantees; validate representative shapes against production-like data before rollout and use an application-maintained indexed scalar projection when a larger collection needs that ordering.

## Metrics and initial SLO evidence

Metrics are disabled by default. Set `PGBASE_METRICS_TOKEN` to expose a Prometheus-compatible `GET /metrics` endpoint on the application listener. Scrapers must send exactly one `Authorization: Bearer <token>` header. Keep the listener private behind a monitoring network or authenticated reverse proxy even though pgBase also verifies the bearer token. The response is never cached.

The supplied alerts assume the Prometheus job is named `pgbase`. A minimal static scrape uses Prometheus's file-backed HTTP authorization so the token is not embedded in the configuration:

```yaml
scrape_configs:
  - job_name: pgbase
    scheme: https
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /run/secrets/pgbase_metrics_token
    static_configs:
      - targets: ["pgbase.example.com:443"]
```

The credentials file must be readable only by the scraper and contain the same secret injected as `PGBASE_METRICS_TOKEN`. Replace the static target with the deployment platform's service discovery when appropriate. If a different job name is required, update the `PgBaseMetricsScrapeUnavailable` selector in the supplied rules at the same time. See the official [Prometheus HTTP configuration reference](https://prometheus.io/docs/prometheus/latest/configuration/configuration/#http_config).

Keep an orchestrator or load-balancer probe polling `/health/ready`; the database and migration gauges represent the latest bounded readiness evaluation rather than running a second telemetry-only database poller. The bundled container health check already provides this evaluation. HTTP acceptance and schema-listener gauges have lifecycle-owned writers and do not depend on scrape traffic.

A request whose client disconnected before the response was complete is counted as `4xx`, not `5xx`: the request log and process log record it as status 499 (the nginx "client closed request" convention, never sent to a client), so the supplied 5xx alert does not fire on clients that give up. A 500 from a client that is still connected stays `5xx`.

Request-log cleanup reports each attempt as `pgbase_application_operations_total{component="request_log",operation="request_log_prune"}` with outcome `success`, `budget` (the statement or batch deadline ran out), `failure` or `canceled`. Each cleanup deletes at most 5,000 expired rows and 5,000 rows over `Operations.RequestLogMaximumRows`, oldest first, so a backlog shrinks with every batch instead of one large delete timing out forever. The first failed cleanup logs the warning `request log cleanup failed`, repeated at most every five minutes while failures continue, and the first success after them logs `request log cleanup recovered`. `pgbase doctor` warns with `request_log_cleanup_behind` when the request log spans more than twice its row cap (100,000 by default as seen by the CLI), which only happens after cleanup has failed for a long time.

Mail that unauthenticated requests trigger (user password reset and email one-time codes, administrator password reset) and the opt-in sign-in alert run where no caller sees their result: the request answers the same way whether or not mail was sent. Each such message reports `pgbase_application_operations_total{component="mail",operation="mail_send"}` with outcome `success`, `failure` or `canceled`, and a job the in-memory mail queue refuses because it is full (256 user jobs, 64 administrator jobs) or shutting down reports `operation="mail_enqueue",outcome="unavailable"`. A failure also logs the warning `queued mail was not sent` with `purpose`, `stage` (`lookup`, `issue`, `template`, `send` or `cleanup`), `auth_collection_id` and the mail server's error with addresses and secrets removed; a dropped job logs `mail queue full, job dropped`. Requests for an unknown address and collections without an `auth_alert` template log nothing. Alert on a nonzero rate of `mail_send` failures: it usually means expired SMTP credentials or a rejected sender domain.

Background work has its own series. Each scheduled job handler run reports `pgbase_application_operations_total{component="jobs",operation="job_run"}` with outcome `success`, `failure` or `canceled` (shutdown) and its duration; job names are application-defined, so they are never a label, and the Jobs page shows which job failed. Finished backup manager operations report `component="backup"` with `operation="backup_create"` or `"backup_restore"` and outcome `success` or `failure`. Calls to the configured file object store report `component="storage"` with `operation` `storage_put`, `storage_get` or `storage_delete`; a missing object counts as `success`, and `failure` usually means the storage destination rejects requests. Delivered-outbox retention reports `component="realtime",operation="realtime_outbox_prune"` and the row counter `pgbase_realtime_outbox_pruned_total` (see [Realtime](realtime.md#outbox-retention)).

Durable state is read from PostgreSQL at scrape time, at most once every 15 seconds per instance with a two-second deadline, and shared by every scrape in between: `pgbase_realtime_outbox_pending`, `pgbase_realtime_outbox_dead` and `pgbase_realtime_outbox_oldest_pending_age_seconds` for realtime delivery, `pgbase_jobs_failing` for enabled scheduled jobs whose latest run failed, and `pgbase_backup_last_success_timestamp_seconds` for the newest retained backup archive (absent until one is published). These are cluster-wide values, so every replica reports the same numbers; aggregate them with `max`, not `sum`. If the sample fails, the gauges are left out of that scrape rather than reported stale. The supplied rules alert on failing mail, failing jobs, a backup older than 26 hours, dead realtime deliveries and a realtime backlog older than five minutes; adjust the backup threshold to your schedule.

The HTTP series use the registered Go route template, method, and bounded status class. They never label raw paths, collection or record identifiers, query strings, email addresses, client IPs, credentials, SQL, or error text. Pool, transaction-retry, schema/listener, readiness, migration, administrator-auth, and relation schema/write/delete/expand series follow the same bounded-label rule. Each pgBase instance owns a private registry; aggregate replicas in Prometheus rather than sharing in-process state. The numeric series ceiling and histogram bucket budget are recorded in the [operational telemetry design](superpowers/specs/2026-08-31-operational-telemetry-design.md#초기-series-예산).

Start capacity work by recording at least three comparable staging runs, then define latency and error objectives from those measurements. The supplied dashboard and alerts are initial operational guardrails, not a throughput or SLO guarantee. Do not weaken route limits, query bounds, pool headroom, or readiness policy solely to make a dashboard green.

Import [`deployments/observability/grafana-dashboard.json`](../deployments/observability/grafana-dashboard.json) into Grafana and load [`deployments/observability/prometheus-alerts.yml`](../deployments/observability/prometheus-alerts.yml) as Prometheus-compatible rules. The 5xx and pool thresholds are deliberately labeled initial guardrails; replace them only after retaining the staging evidence used to choose the new objective.

## TLS and reverse proxies

pgBase serves HTTP and does not expose a TLS certificate flag. Terminate TLS at a reverse proxy or platform load balancer, keep the backend listener private, and set `PGBASE_PUBLIC_URL=https://your-exact-host.example`.

The server's fixed request timeouts (15-second read, 30-second write) do not bound managed-file transfers, multipart batches or `PGBASE_PUBLIC_DIR` files: those roll their deadlines forward while bytes keep moving, up to 30 minutes per request (see [Files and events](public-api.md#files-and-events)), and backup archives have their own 30-minute window. Give the proxy compatible request-body, response and idle timeouts, or it ends large transfers first.

Configure `PGBASE_TRUSTED_PROXIES` with only the actual proxy network ranges. Forwarded scheme and client addresses are ignored from an untrusted peer. pgBase walks `X-Forwarded-For` from the trusted side and selects the first untrusted address. Entries to the left of that address are never read, so a client cannot invalidate the chain by sending its own malformed `X-Forwarded-For`. A malformed entry reached through trusted hops only leaves the client address unknown: authentication endpoints answer 400 `invalid_request`, rate limits share one bucket for such requests and request logs record no address. The RFC 7239 `Forwarded` and `X-Real-IP` headers are not read. Do not trust `0.0.0.0/0` or `::/0` merely to make proxying work.

Without this configuration every client behind the proxy has the proxy's address: they share one network rate-limit bucket, one anonymous realtime bucket of 16 streams (see [Realtime](realtime.md)), and request logs show the proxy. The server warns once per process in its log when a request shows this:

- `forwarding_headers_untrusted_peer`: a peer outside the trusted proxies sent `X-Forwarded-For`, `Forwarded` or `X-Real-IP`. Trust that proxy's address. A private, loopback or link-local peer is logged exactly; a public one only as its /24 or /64. If pgBase has no proxy in front, a client sent the headers itself and the warning can be ignored.
- `forwarding_header_unread`: a trusted proxy sent `Forwarded` or `X-Real-IP` but no `X-Forwarded-For`. Configure it to send `X-Forwarded-For`.

`pgbase doctor` cannot report this: it sees neither the traffic nor the encrypted proxy setting.

The bundled cookie-authenticated administrator UI must share the API origin. Administrator reads allow non-browser clients that omit `Origin`, but a browser that sends `Origin` must send the exact public origin; mutations additionally require `X-PgBase-CSRF`. `PGBASE_CORS_ALLOWED_ORIGINS` controls non-credentialed browser response visibility and preflight only. An allowed preflight carries `Access-Control-Max-Age: 7200`, so browsers reuse it for up to two hours (Chromium's cap) instead of repeating it before each call. It never grants cookie-authenticated read, setup, login, or mutation authority to another origin, and global CORS responses do not opt into browser credentials. A future cross-origin administrator client requires credentials designed separately from the `SameSite=Lax` cookie. Wildcards are rejected. With an HTTPS public URL, administrator cookies are issued with `Secure`.

## External PostgreSQL

- Use a dedicated database and role for one pgBase project.
- Do not run pgBase as a PostgreSQL superuser in production. Backup restore executes the archive's SQL with this role, so with a superuser an administrator-uploaded or tampered archive runs arbitrary SQL as superuser. Use a `nosuperuser` role that owns the project database (add `createdb` only for the administrator backup console's restore). `pgbase doctor` warns with `database_role_superuser` while the role is a superuser. See [restore trust model](backup-restore.md#restore-trust-model-and-database-role).
- Grant the role permission to create and modify objects in `pgbase_meta`, `app`, and `pgbase_relation`; migrations and collection/relation DDL require it.
- Require encrypted, verified transport for non-local PostgreSQL.
- Pooled sessions pin `search_path` to `pg_catalog`; application relations are schema-qualified so caller- or role-controlled schemas cannot capture unqualified object resolution.
- Size the request/background pool with `pool_max_conns` in `PGBASE_DATABASE_URL`, or omit it to use the default of `2 × GOMAXPROCS + 8` connections, at most 64 (12 in a two-CPU container; `GOMAXPROCS` follows the container's CPU limit). Connections open only when used. An explicit value must be at least 4, including schema/apply headroom. `pgbase doctor` warns with `database_pool_small` when the pool is below `GOMAXPROCS + 8`: one request connection per CPU plus room for the background loops, so smaller pools queue requests behind background work under load. Run doctor inside the server's container so it sees the same CPU limit. The schema catalog listener uses one additional dedicated connection after acquiring the same secure session configuration and backup-writer gate. Budget at least `pool_max_conns + 1` database connections per instance for these paths, plus the existing coordination, migration, backup, monitoring, and operator connections. Listener reconnect briefly acquires a pool slot before detaching it; the pool maximum itself is unchanged.
- In the final qualification diagnostic fixture, budget **4 request/background pool connections + 1 dedicated schema listener + 1 existing backup writer-gate connection + 1 diagnostic observer = 7 persistent client connections**, one more than the previous total of 6. The observer exists only when diagnostics are running; it is not an always-on production connection. Background maintenance workers and other coordination, migration, monitoring or operator sessions require separate headroom.
- This persistent baseline is not a total `max_connections` limit. Each active storage operation can also hold an initialized dedicated coordination session outside the request pool; admission permits up to 64 operations per storage controller, at most 16 of them for the requests of one caller (user, administrator, service token, or anonymous IPv4 address or IPv6 /64), and release closes its session. Configure trusted proxies so anonymous callers behind a reverse proxy do not share one caller's share. Object downloads instead borrow from up to eight reusable coordination sessions per process (beyond eight they open dedicated ones); a reusable session releases its locks on return, keeps only the backup-writer gate, and is closed after about a minute idle or when the pool closes. Downloads count against the same 64 operations and per-caller share. Size additional headroom for the configured number of controllers, overlapping storage operations, migrations, backup and operators; the seven-client diagnostic observation does not measure that worst case.
- Back up all three pgBase schemas together. See [Backup and restore](backup-restore.md).

## Health, rollout, and shutdown

`GET /health/live` returns HTTP 200 while the process HTTP path is alive; a PostgreSQL outage alone does not make liveness fail. `GET /health/ready` returns HTTP 200 only while HTTP is accepting, PostgreSQL is reachable, system migrations are current, and the schema listener is synchronized. A failed readiness response is HTTP 503 with safe component names, not raw dependency errors. Concurrent readiness probes share one dependency evaluation and reuse it for at most 250 ms; the local shutdown gate still overrides a cached success immediately. Public administrator setup-status checks use the same bounded reuse window and successful setup invalidates it immediately.

Use liveness only to detect a stuck process. Use readiness for load-balancer admission and rollout gates. The container health check invokes `/pgbase healthcheck --url http://127.0.0.1:8090/health/ready` and requires no shell or curl.

On SIGTERM, pgBase marks readiness false, stops accepting new requests, cancels background work, and drains HTTP requests for up to `PGBASE_SHUTDOWN_TIMEOUT`. The bundled Compose profile applies `PGBASE_STOP_GRACE_PERIOD` to both the container `stop_grace_period` and the application, so one variable moves both, and requires at least a five-second margin over the application timeout. Keep the equivalent margin in other orchestrators. Requests exceeding the grace period can be interrupted.

A correct shutdown ends with exit code 0. Exit code 137 means the orchestrator's grace period expired and the container was killed mid-drain; treat it as a configuration fault rather than a normal stop. Verify a rendered profile before deploying it:

```console
docker compose --env-file deployments/.env -f deployments/docker-compose.yml config
```

and confirm that the rendered `stop_grace_period` is at least `PGBASE_SHUTDOWN_TIMEOUT + 5s`. pgBase refuses to start when the margin is smaller, so a profile that renders is not automatically a profile that runs.

## Secret rotation

- Rotating `PGBASE_TOKEN_SECRET` invalidates existing administrator sessions, CSRF tokens, signed cursors, and the current rate-limit hash namespace. Update all instances together and expect administrators to sign in again.
- Runtime settings (`batch`, request-log policy, trusted proxies, managed-backup schedule, and application branding) are stored as authenticated ciphertext. To rotate their dedicated key, invoke `App.RotateRuntimeSettingsEncryptionKey` from trusted in-process operator code while every process still has the old key, then deploy the replacement key selected through `PGBASE_RUNTIME_SETTINGS_ENCRYPTION_ENV` (or `--encryption-env`) to every process and restart them. Do not let an old-key process write settings after the rotation.
- Rotating `PGBASE_SETUP_TOKEN` changes only first-administrator bootstrap credentials. After an administrator exists, setup stays unavailable regardless of the token.
- Rotating `PGBASE_METRICS_TOKEN` requires a coordinated application rollout and Prometheus credentials-file reload. One pgBase instance accepts one metrics token with no old/new overlap, so keep the scrape-down alert under maintenance or use separate old/new scrape jobs for the two target batches during a zero-blind-spot rolling rotation; remove the old job only after every new-token target reports `up == 1`.
- `pgbase admin reset-password --email EMAIL --password-stdin` replaces an administrator password, revokes all sessions for that administrator, and clears that account's login lockout. Use it as the host-authorized recovery path after repeated failed logins.
- `pgbase admin upsert --email EMAIL --password-stdin` creates an absent administrator or reactivates an existing administrator with a new password and revoked sessions. Reactivation retains that administrator's OTP and IP policy. `admin update` is an alias for this password-changing operation; it has no other update fields. `admin delete --email EMAIL` refuses to delete the final active administrator.
- `pgbase admin otp enable --email EMAIL --secret-stdin` stores a base32 TOTP secret encrypted under `PGBASE_TOKEN_SECRET` and invalidates that administrator's sessions. A protected administrator must submit `otpCode` with the normal admin login request; the embedded UI prompts after an `otp_required` response. `admin otp disable --email EMAIL` removes the factor and invalidates sessions; it is the recovery path for an administrator who lost the authenticator (there are no administrator recovery codes).
- `pgbase admin otp email --email EMAIL` (requires SMTP) mails a one-time six-digit code, valid for 5 minutes, and prints its ID and code. `POST /api/admin/auth/otp/complete` with `{otpId,code}` redeems it and applies the administrator's IP allowlist. It does not bypass TOTP: for an administrator with TOTP enabled, a correct code alone answers HTTP 401 `otp_required` and leaves the email code unused; resend the same body with `otpCode` set to a current authenticator code. A wrong or already used authenticator code is rejected and counts as a failed attempt. An authenticator time step accepted by either login path cannot be used again on the other. The embedded UI has no email-code sign-in form; this endpoint is for API clients.
- `pgbase admin ip allow|deny --email EMAIL --cidr CIDR` manages canonical CIDR entries; `admin ip list --email EMAIL` prints them. Once entries exist, login and every administrator session request must originate within one allowed prefix. Proxy forwarding is honored only for `PGBASE_TRUSTED_PROXIES`. The administrator profile API shows the address it sees and refuses a list that would exclude the caller; the CLI is the override.
- Rotate a PostgreSQL password in a coordinated database/application change so old connections can drain and new instances receive the new `PGBASE_DATABASE_URL` without exposing it.

## Managed backup upgrade note

`pgbase serve` with `PGBASE_BACKUPS_DIRECTORY` registers the scheduled `pgbase.managed-backup` job. The first start that registers it clears stored `backups.enabled`/`backups.keep` values, which earlier releases ignored under `pgbase serve`, and logs a warning. Scheduled backups stay off and archives keep being pruned by the Backup storage retention until an administrator changes the settings. Before deploying, check `SELECT enabled FROM pgbase_meta.scheduled_jobs WHERE name='pgbase.managed-backup'`: a row there (created by an embedding application or by `pgbase js watch` / user-migration commands run with `PGBASE_BACKUPS_DIRECTORY`) skips that clearing, so review the stored backups settings first. Retention precedence is a positive Settings **Keep**, otherwise the Backup storage value (seeded once from `PGBASE_BACKUPS_RETENTION`); see [S3 backups](backup-s3.md).

## Zero-downtime limits

Multi-instance serving is supported against one shared database, but zero-downtime upgrades are not guaranteed. The Production Kernel has no online-DDL mechanism, down-migration command, read-replica routing, or compatibility promise between arbitrary v0.x binaries and schemas. Collection and relation DDL can acquire PostgreSQL locks. A system migration may require a maintenance window; follow release-specific guidance and prefer a tested stop-migrate-start sequence whenever compatibility is uncertain.

## Public user registration and collection access

`PGBASE_USER_REGISTRATION` defaults to `false`. Set it to `true` to expose self-registration in builds containing the post-v0.1.0 public-user capability; login and existing Bearer sessions are independent of the registration switch. The bundled Compose file forwards this setting from its environment file. Sessions last 24 hours and can be revoked with logout. Public and administrator sessions use separate tables and token domains.

Public record access is separately default-denied per collection. An administrator enables owner-only access through `/api/admin/collections/{collection}/user-access`. Incoming or outgoing relations make the public record capability unavailable until relation-aware authorization is implemented. See [user access](user-access.md) for exact routes, limits, and examples, and [upgrades](upgrades.md#public-identity-and-owner-access-system-migrations-1011) before using an existing database.
