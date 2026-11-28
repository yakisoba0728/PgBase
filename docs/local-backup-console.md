# Offline CLI backup and restore

PgBase can create a consistent local backup of PostgreSQL and local file storage. Stop every PgBase server and any external SQL writer connected to the database before either operation. Older PgBase binaries and external SQL clients do not participate in this advisory-lock protocol and must remain stopped for the entire operation. The command takes an exclusive PostgreSQL advisory lock and refuses to run while a participating server is active.

The database URL and file settings come from the normal `PGBASE_*` environment. These offline CLI commands support local file storage. The running administrator backup console can also snapshot S3-backed file bytes and store archives in an [independent local/S3 backup repository](backup-s3.md); its managed snapshot/restore contract is separate from these commands.

```sh
pgbase backup create --directory /srv/backups/pgbase-2026-09-09
pgbase backup verify --directory /srv/backups/pgbase-2026-09-09
```

Run `backup create` with the same `PGBASE_FILES_DRIVER=local`, `PGBASE_FILES_LOCAL_DIRECTORY` and files volume as the server. When the database records local file storage (a server ran with `PGBASE_FILES_DRIVER=local`), or, on a database without that setting, already references stored files, `backup create` refuses to run without a local file directory instead of writing a database-only archive. A deployment that never configured file storage still backs up the database alone.

The destination must not exist. PgBase writes into a private temporary sibling and renames it only after the database dump, copied files, manifest, and SHA-256 inventory are complete. `manifest.json` records the PostgreSQL major version, creation time, database artifact, and every local file. Verification rejects unknown manifest fields, unsafe paths, symlinks, missing files, added files, and hash or size changes.

Restore requires the same major version for the PostgreSQL server, `pg_restore`, and the backup. The target database must be fresh and empty, with no other client sessions. A recovery set containing files requires a configured local file target. When local file storage is configured, `PGBASE_FILES_LOCAL_DIRECTORY` must point to a path that does not exist.

```sh
pgbase backup restore --directory /srv/backups/pgbase-2026-09-09
```

The database restore uses one transaction. PgBase installs files from a fresh staging directory before `pg_restore` begins, so they are available when the database commits. If `pg_restore` reports an error, PgBase removes the installed files only after confirming the database transaction rolled back. When the database may have committed, PgBase returns an error and retains the file target. Inspect the database and files together before clearing either target or retrying the restore. The verified backup remains available for another recovery attempt.

Install `pg_dump` and `pg_restore` from the PostgreSQL major version used by the server. Connection settings are passed through libpq environment variables, and the password is written only to a temporary mode-0600 passfile; the database URL and password are not placed in child-process arguments.

Keep `PGBASE_TOKEN_SECRET` and the remaining protected project configuration separately: a database-and-files recovery set does not include process environment settings. Reuse the project token secret to decrypt persisted OAuth and SMTP secrets after recovery. Run `pgbase doctor --json` against the restored target before starting it.

Backup commands require connection identity in the PostgreSQL URL authority/path. Query parameters that override host, port, user, password, database or service identity are rejected before database inspection; pool and TLS query options remain supported. This keeps the checked database and the database used by the child tool identical.

`pg_dump` and `pg_restore` trust the same certificate roots as `pgbase serve`. With `sslmode=verify-full` and no `sslrootcert` in the URL, they use an inherited `PGSSLROOTCERT`, then `~/.postgresql/root.crt` when it exists, and otherwise the system trust store (`PGSSLROOTCERT=system`). The system store needs libpq 16 or later; the official image bundles 16/17/18 clients and points them at its CA bundle through `SSL_CERT_FILE`. libpq refuses the system store with `verify-ca`, so a `verify-ca` URL needs `sslrootcert=/path/to/ca.crt` (or an inherited `PGSSLROOTCERT`, or `~/.postgresql/root.crt`) for backups even though `serve` falls back to the system store. For a private CA, add `sslrootcert=/path/to/ca.crt` to `PGBASE_DATABASE_URL`.

## Administrator backup console

Web restore activation requires exclusive access by PgBase applications to the source database. Stop the other instances, including older builds, before restoring. Before starting any of them again, point all instances at the activated database and restored file store. Each instance starts with its own configured target or its own activation receipt.

With `PGBASE_BACKUPS_DIRECTORY` set, `pgbase serve` also exposes the online administrator backup routes. `POST /api/admin/backups` and `POST /api/admin/backups/{id}/restore` return a job receipt to poll with `GET /api/admin/backup-jobs/{id}`. `GET /api/admin/backup-jobs` returns `{items}` with the operations that are still running in this process (create and restore are serialized, so at most one), letting a console re-attach after a reload without remembering the job id. Uploads and deletes are synchronous and never appear there. `GET /api/admin/backups` lists only fully published archives; an archive pruned or deleted while the list is being read is omitted rather than failing the request. The scheduled `pgbase.managed-backup` job and the backup retention apply to `pgbase serve` as described in [local jobs](local-jobs.md) and [S3 backups](backup-s3.md): a positive **Keep** in Settings wins, otherwise the Backup storage retention (seeded once from `PGBASE_BACKUPS_RETENTION`) applies, and `0` there keeps every archive.
