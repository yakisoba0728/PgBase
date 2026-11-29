# Backup and restore

A valid pgBase backup contains the project database's `pgbase_meta`, `app`, and `pgbase_relation` schemas from one consistent point in time. `pgbase_meta` contains administrators, sessions, catalog/relation definitions, migration history, record revisions, audit events, outbox rows, and idempotency results. `app` contains physical collection tables and inline single-relation UUID columns/FKs/indexes. `pgbase_relation` contains ordered multiple-relation edge tables plus their integrity functions and triggers. Omitting any one schema does not produce a recoverable project.

Environment configuration and secrets are outside PostgreSQL. Store the deployment configuration, `PGBASE_TOKEN_SECRET`, setup policy, TLS configuration, and database credentials separately in a protected secret/configuration system. Never put them in the database dump or backup logs.

Archives created through the administrator console are pruned by the retention described in [S3 backups](backup-s3.md): a positive **Keep** in Settings, otherwise the Backup storage retention (seeded once from `PGBASE_BACKUPS_RETENTION`).

Administrator backup archive uploads and downloads are bounded to 2 GiB and a 30-minute transfer window. PgBase overrides the normal HTTP connection read and write deadlines only for those two streaming routes. Configure any reverse proxy or load balancer in front of PgBase with compatible request-body, response, and idle timeouts; an upstream timeout can still end the transfer earlier.

## Restore trust model and database role

A backup archive is executable input, not inert data. Restoring one runs `pg_restore` over the archive's `database.dump` with the role in `PGBASE_DATABASE_URL`, for both the administrator console and `pgbase backup restore`. Whatever SQL the dump contains runs with that role's privileges.

What PgBase validates before restoring an uploaded or stored archive:

- The archive is a gzip tar of regular files only: `manifest.json`, `database.dump` and `files/...`. Entry names must be clean relative paths. Compressed size, expanded size and entry count are bounded. Trailing data is rejected.
- `manifest.json` is strict JSON with no unknown fields and a known format version. Every artifact's size and SHA-256 must match it, with no missing, extra, duplicate or unsorted files.
- When an archive is restored from the backup repository, its stored size and SHA-256 are checked again while it streams.
- The backup's PostgreSQL major, the `pg_restore` major and the server major must all be equal.
- The restore target is a new database. Managed restore creates `pgbase_restore_<uuid>` from `template0`. The offline CLI target must be empty and have no other sessions. `pg_restore` runs with `--single-transaction --no-owner --no-acl --exit-on-error`.
- Local uploaded files are installed before `pg_restore` runs. Every restored file and directory is fsynced and the staged tree is renamed into place with its parent directory synced, so the restored database can never commit ahead of the object bytes it references. `pgbase backup create` likewise syncs the dump, the copied files, `manifest.json` and their directories before publishing the backup directory.

What PgBase does **not** validate: who created the archive, or what SQL the dump contains. The manifest checksums are written by whoever produced the archive. They detect corruption, not tampering. Nothing signs or authenticates an archive. `--no-owner`/`--no-acl` only skip ownership and grant statements. Function bodies, extension creation and other SQL in a crafted dump still run.

So treat these as equivalent to running SQL as the PgBase database role:

- **Administrators** (and, before the first administrator exists, the holder of `PGBASE_SETUP_TOKEN`) can upload and restore archives.
- **Write access to the backup repository** (the backup directory or the S3 bucket and prefix) lets someone replace an archive together with its recorded metadata.

Only restore archives that came from your own PgBase deployment, and protect the backup repository like the database credentials.

### Use a non-superuser owner role

If the PgBase role is a PostgreSQL superuser, a hostile or tampered archive can do anything a superuser can. That includes reading other databases, creating roles, and running programs on the database host through `COPY ... PROGRAM` or untrusted procedural languages. The bundled development Compose file creates its PostgreSQL user through the official image's `POSTGRES_USER`, which makes that user a superuser. `pgbase doctor` reports this as the `database_role_superuser` **warning**. A warning does not change `"ok"` or the exit code.

For production, connect PgBase as a dedicated role that owns the project database and is not a superuser:

```sql
create role pgbase login password '...' nosuperuser createdb nocreaterole noreplication nobypassrls;
create database pgbase owner pgbase;
```

`createdb` is needed only for the administrator backup console, because managed restore creates a new database beside the source database. Leave it off if you restore only with the offline CLI into a database you created yourself. Extensions used by your project must be trusted extensions, or must already be installed by a superuser. Otherwise a non-superuser restore of a dump that creates them fails, and the failed restore rolls back. Moving an existing deployment off a superuser role is an operator change: create the new role, then transfer ownership of the database and the `pgbase_meta`, `app` and `pgbase_relation` schemas and their objects (for example with `reassign owned`) during a maintenance window. Then point `PGBASE_DATABASE_URL` at the new role and confirm `pgbase doctor` no longer shows the warning.

## Logical backup with pg_dump

Use client tools compatible with the server. Keep connection parameters in a protected libpq service file and passwords in a separate mode-`600` passfile so neither the URL nor the password appears in shell history or process arguments. Create the files outside the repository and open them with an editor:

```sh
umask 077
pgbase_secret_dir="${XDG_CONFIG_HOME:-$HOME/.config}/pgbase"
install -d -m 700 "$pgbase_secret_dir"
touch "$pgbase_secret_dir/pg_service.conf" "$pgbase_secret_dir/pgpass"
chmod 600 "$pgbase_secret_dir/pg_service.conf" "$pgbase_secret_dir/pgpass"
${EDITOR:-vi} "$pgbase_secret_dir/pg_service.conf"
${EDITOR:-vi} "$pgbase_secret_dir/pgpass"
```

Define backup and restore targets in `pg_service.conf`, using TLS verification for remote PostgreSQL:

```ini
[pgbase-backup]
host=database.example
port=5432
dbname=pgbase
user=pgbase
sslmode=verify-full

[pgbase-restore]
host=restore-database.example
port=5432
dbname=pgbase_restore
user=pgbase
sslmode=verify-full
```

Enter the matching credentials in `pgpass`; replace each password only inside the editor or through your secret provisioner:

```text
database.example:5432:pgbase:pgbase:replace-with-backup-password
restore-database.example:5432:pgbase_restore:pgbase:replace-with-restore-password
```

Escape literal `:` and `\` characters in passfile fields with `\`. Then select the protected files through libpq environment variables and run the dump without a connection argument:

```sh
export PGSERVICEFILE="$pgbase_secret_dir/pg_service.conf"
export PGPASSFILE="$pgbase_secret_dir/pgpass"
PGSERVICE=pgbase-backup pg_dump \
  --format=custom \
  --no-owner \
  --no-acl \
  --schema=pgbase_meta \
  --schema=app \
  --schema=pgbase_relation \
  --file=pgbase.dump
pg_restore --list pgbase.dump > pgbase.dump.list
```

The custom format is compressed and supports selective inspection, but restore all three schemas together. Schedule dumps when collection or relation DDL is not being applied. `pg_dump` provides a transactionally consistent database snapshot; PostgreSQL point-in-time recovery is preferable when recovery-point objectives include writes after the last logical dump.

Encrypt backups at rest, restrict access, copy them off the database host, retain multiple generations, and test restoration regularly. A backup that has not been restored is unverified.

## Point-in-time recovery

For PostgreSQL PITR, configure regular physical base backups plus continuous WAL archiving using your PostgreSQL platform's supported procedure. Monitor WAL archival, retention, encryption, and restore tests. Recover the entire pgBase database to one target time so `pgbase_meta` migration/catalog and record-artifact state, `app` records/inline relations, and `pgbase_relation` ordered edges remain consistent; do not splice schemas from different recovery points.

## Restore drill

Restore into a new, empty database first. Do not restore over a running project.

The repository runs this same procedure as an executable drill. It seeds a project through the administrator and record APIs, dumps it, restores it into an empty database, and then checks the restored project against the list below on PostgreSQL 16, 17 and 18:

```console
go test -tags=restore ./tests/restore
```

The drill starts its own PostgreSQL containers and builds pgBase from the working tree. A release runs the same command against the published candidate, which makes it refuse any image that is not digest-pinned and removes the source-build path entirely:

```console
PGBASE_RESTORE_CANDIDATE_IMAGE=ghcr.io/webisnoteasy/pgbase@sha256:... \
PGBASE_RESTORE_EXPECTED_VERSION=vX.Y.Z \
  go test -tags=restore ./tests/restore
```

Use the drill as the reference for what a restore must prove; the manual steps below are the same procedure against a real backup target.

1. Stop all pgBase instances that could connect to the restore target.
2. Create an empty target database owned by the pgBase database role.
3. Require the `pg_restore` client major to match the target server major. This prevents a newer client from replaying settings that an older server does not recognize:

   ```sh
   set -eu
   export PGSERVICEFILE="${XDG_CONFIG_HOME:-$HOME/.config}/pgbase/pg_service.conf"
   export PGPASSFILE="${XDG_CONFIG_HOME:-$HOME/.config}/pgbase/pgpass"
   client_major="$(pg_restore --version | awk '{print $3}' | cut -d. -f1)"
   server_version_num="$(PGSERVICE=pgbase-restore psql --no-psqlrc --tuples-only --no-align --command 'show server_version_num')"
   case "$client_major:$server_version_num" in
     *[!0-9:]*|:*) echo "could not determine PostgreSQL client/server major versions" >&2; exit 1 ;;
   esac
   server_major="$((server_version_num / 10000))"
   if [ "$client_major" -ne "$server_major" ]; then
     echo "pg_restore client major $client_major must match server major $server_major" >&2
     exit 1
   fi
   ```

   Use the server distribution's client tools or a PostgreSQL container pinned to the server major if the check fails.
4. Restore the custom dump:

   ```sh
   PGSERVICE=pgbase-restore pg_restore \
     --dbname='service=pgbase-restore' \
     --single-transaction \
     --no-owner \
     --no-acl \
     --exit-on-error \
     pgbase.dump
   ```

5. Configure the restored instance with the separately protected token secret and the restored database URL. If the original `PGBASE_TOKEN_SECRET` is not restored, existing sessions and signed cursors will be invalid; stored records and administrator password hashes remain in the database.
6. Have the secret manager inject the restored `PGBASE_DATABASE_URL` and `PGBASE_TOKEN_SECRET` into the operator environment without rendering either value in the command line. Using the same pgBase release that produced the backup, verify migration state and database invariants:

   ```sh
   pgbase migrate status
   pgbase doctor --json
   ```

   Require the doctor JSON result to contain `"ok":true`. Findings with `"severity":"warning"` (such as `database_role_superuser` or `backup_endpoint_plaintext`) are deployment advice. They do not set `"ok":false` and do not indicate a failed restore. Relation-aware doctor checks metadata bindings and all pgBase-owned relation columns, foreign keys, edge tables, constraints, indexes, functions, and triggers; treat any missing, mismatched, or orphaned relation object as a failed restore.

7. Start one pgBase instance and require `/health/ready` to return HTTP 200. Through the administrator-authenticated HTTP record API, verify representative scalar records, raw single/multiple relation UUIDs and their order, `?expand=` results, and matching ETags. Replaying an original `Idempotency-Key` with the same body must return the original record, ETag, and `Location` rather than creating a duplicate; a restore that lost the idempotency results would create one. Where the drill permits a disposable mutation, use `Idempotency-Key`/`If-Match` to exercise a relation PATCH and a configured delete action, then confirm the expected record state. Do not use direct SQL as the validation path because it bypasses the Record Operations contract being tested.

8. Confirm the restored instance closes any schema operation the lost source instance left in progress. `pgbase_meta.schema_operations` rows in `running` or `unknown` status are reconciled to `committed` or `failed` shortly after startup; a row that stays unresolved means schema-operation maintenance is not running against the restored database.

For disaster recovery, promote a fully validated PITR target or restored database, update the secret-managed `PGBASE_DATABASE_URL`, and roll out all instances. Keep the damaged source isolated until the recovered project has been accepted.

When the backup and restore work is complete, unset `PGSERVICEFILE`, `PGPASSFILE`, and `pgbase_secret_dir`. Retain or securely remove the protected libpq files according to the operator's credential-rotation policy.

## Local file objects

The raw PostgreSQL dumps described above include file metadata but not object bytes. The managed administrator backup console additionally snapshots referenced local/S3 object bytes; see [backup repositories and recovery](backup-s3.md). For manual PostgreSQL backups, Drain all PgBase writers and cleanup workers, then back up the database and the entire local file directory as one recovery set. Restore both into new locations with the same token secret before starting the application. The restore drill now copies the file directory independently and downloads a file through the restored authenticated HTTP API, checking its exact bytes and MIME type. S3-compatible production recovery must retain object versions for the intended PostgreSQL recovery point; this local filesystem drill does not qualify that deployment.

Managed online backups include extension filesystem objects as well as ready record files and their thumbnails/variants. The object inventory and database dump use the same PostgreSQL snapshot, and garbage collection remains fenced until the selected immutable object versions have been copied. A restored backup can read those objects from its independent local file directory even after the source objects have been deleted. Backups created before this extension-object inventory fix may omit those bytes; create a new backup with the fixed version, since restoring an older archive cannot recover bytes it never contained.

The disposable WAL marker drill is `scripts/test-local-pitr.sh`; details and measured limits are in [local verification](local-verification.md).
