# Local development

Prerequisites: Docker Compose, Go 1.27.5 (automatic toolchain download is supported), OpenSSL, and Node 24 for UI/SDK development. From the repository root:

```sh
scripts/dev-local.sh
```

The script creates a PostgreSQL 17 container on loopback port 55440, builds and starts PgBase at <http://127.0.0.1:8090/admin/>, and starts a local mail inbox at <http://127.0.0.1:8025>. SMTP listens on loopback port 1025. The first start generates private settings at `.local/pgbase/environment`, including the setup token required by the admin onboarding page. Open that local file to copy the setup token; do not commit it or share its contents.

User registration, mail actions, and local file storage are enabled. Verification, reset, and email-change messages appear in the local inbox; links open a confirmation page and require an explicit confirmation. This inbox is a development tool with no external mail delivery. The persisted database uses the Compose `data` volume; files live in `.local/pgbase/files`. Restarting the script reuses both. Ctrl-C stops PgBase and its mail process. Stop PostgreSQL without deleting data with:

```sh
source .local/pgbase/environment
docker compose -f deployments/local/docker-compose.yml stop
```

The inbox shows the latest 100 messages. The browser calls `GET /messages?view=text` to show decoded subjects, plain-text bodies and complete confirmation links. Use `GET /messages` for the stored messages with their original mail headers and transfer encoding.

Do not run two copies on the same ports. If a port is already occupied, stop the previous local process before restarting. The generated environment is a Bash source file and should only contain locally trusted settings. The `.local/` directory is ignored by Git.

The [administrator UI](../ui/admin/BUILDING.md) uses the pinned Stratum React package. In `ui/admin`, run `npm ci --ignore-scripts` and `npm run dev`. Run `npm run build` to refresh the embedded production assets before rebuilding PgBase. The SDK and browser example are under `sdk/typescript` and `examples`. The CORS origin of the local example is `http://127.0.0.1:5173`.

This setup has no public domain, TLS termination, cloud deployment, real OAuth client credentials, or production email delivery. Use locally configured mock providers to develop OAuth flows. Jobs and Go mutation hooks are configured through the embedding API; see [local jobs](local-jobs.md).

## Working on the code

- [Application startup](../pgbase/app_construct.go) connects services to the HTTP router. Register each worker and resource with the owning application during construction. [Shutdown](../pgbase/app.go) drains HTTP requests, workers and queued mail before closing the database. The [managed host](../pgbase/managed.go) owns the backup manager across restore switches.
- [Record writes](../internal/recordops/write.go) prepare IDs and writer leases before transaction retries. Use the transaction’s pinned [schema catalog](../internal/schema/catalog.go) for related collections. Treat its maps and slices as read-only. Use `schema.CloneCollection` for an editable copy.
- For UI changes, start with the [Stratum adapters and build instructions](../ui/admin/BUILDING.md). The administrator UI and TypeScript SDK both ship checked-in `dist/` output. Rebuild the affected package with `npm run build` before testing consumers.
- The [browser example](../examples/user-notes/server.js) serves an explicit list of SDK modules. When adding a runtime import, update the list and run `npm --prefix examples/user-notes test` against the rebuilt SDK.

## Running the unit tests

Run `scripts/test-go-unit.sh -count=1` from the repository root in Bash. The release tests run local scripts against fake commands and require `jq` on `PATH`. The unit suite does not need PostgreSQL or a running Docker daemon.

On Windows, use a Git checkout, Git for Windows and a native `jq.exe`. Run the script in Git Bash or use `go test -count=1 ./...` in PowerShell. The script also checks that every skipped test is expected on the current platform. Two file symlink tests require permission to create symbolic links. The directory junction tests run without that privilege.

Use Node 24 for the administrator UI. In `ui/admin`, run `npm ci --ignore-scripts`, `npm run typecheck`, `npm test` and `npm run build`. For the SDKs, use `npm ci` and `npm test` in `sdk/typescript`, then `dart pub get`, `dart analyze` and `dart test` in `sdk/dart`.

To reduce CPU contention during local checks, run each suite separately. These Bash examples limit parallel work for just the command being run.

```sh
GOMAXPROCS=1 GOFLAGS=-p=1 scripts/test-go-unit.sh -count=1 -parallel=1
npm --prefix ui/admin test -- --maxWorkers=1
(cd sdk/dart && dart test --concurrency=1)
```
