# S3 backup archives

Restore archives with the same PgBase release that created them, then follow the separate database upgrade procedure. Managed restore does not promise cross-version schema migration before storage activation.

The official stock image includes pinned PostgreSQL 16, 17 and 18 `pg_dump`/`pg_restore` clients and their runtime libraries. Managed and offline backups select the client matching the server major; exact-major validation remains enforced. Native binaries continue using tools on `PATH` unless the stock bundle is installed. A private, writable, persistent backup directory is still required: set `PGBASE_BACKUPS_DIRECTORY` to a mounted volume owned by the image's nonroot UID/GID 65532. Give the file store its own writable volume, and retain a writable `/tmp` for private connection files. The bundled development Compose `/tmp` limit is not backup capacity; archives, restore staging and restored target files live under the configured backup volume. Size that volume for retained archives plus concurrent dump/restore staging and the restored file tree. The runtime root filesystem may remain read-only. Bundled clients retain TLS certificate/hostname verification, password/SCRAM authentication and compressed archive compatibility. They omit optional GSS/Kerberos client authentication and LDAP service discovery to avoid unused authentication dependencies; native binaries retain their own `PATH` tools.


PgBase can retain backup archives in an S3-compatible bucket while keeping job receipts, restore activation state, and temporary work in the private local backup directory.

Retention counts all archives in the selected repository, including manual, uploaded, and scheduled backups; it does not reserve manual archives. Pruning removes the archives that entered the repository earliest. An uploaded archive enters at its upload time, recorded as `importedAt` in the backup list, while `createdAt` keeps its original backup time; uploading an old archive to restore it therefore does not make it the next archive pruned. Archives published before this field existed are ordered by `createdAt`. One value applies, in this order:

1. **Keep** in the Settings page backups section (`backups.keep`), when it is greater than `0`.
2. Otherwise **Backups to keep** on the Backup storage page. `PGBASE_BACKUPS_RETENTION` only seeds that value when the storage settings row is first created; later changes to the variable have no effect. `0` there keeps every archive.

`backups.keep = 0` falls back to **Backups to keep**. Pruning runs after a successful backup creation or upload. Each archive deletion checks the storage and runtime settings revisions under PostgreSQL locks. If the settings change before a deletion begins, the pass stops and the next backup or upload uses the new policy. When backups overlap across instances, a single pruning pass applies its retention plan. Keep long-lived recovery copies outside the managed repository when they must be exempt from its retention.

Upgrading from a release in which `pgbase serve` did not register the scheduled backup job: on the first start that registers `pgbase.managed-backup`, pgBase clears a previously stored `backups.enabled` and `backups.keep` (they had no effect under `pgbase serve`) and logs a warning. Scheduled backups therefore stay off and pruning keeps following the Backup storage retention until an administrator sets them again. If the stored settings cannot be saved (a rate-limit rule label accepted by an older release), the job is not registered and an error is logged; save the Settings page once and restart. An embedding application whose own backup manager already registered the job keeps its stored values; there, `backups.keep = 0` now falls back to the Backup storage retention instead of keeping every archive.

```sh
PGBASE_BACKUPS_DIRECTORY=/var/lib/pgbase/backups
PGBASE_BACKUPS_S3_BUCKET=pgbase-backups
PGBASE_BACKUPS_S3_PREFIX=production
PGBASE_BACKUPS_S3_REGION=us-east-1
PGBASE_BACKUPS_RETENTION=14
```

For an S3-compatible service, set `PGBASE_BACKUPS_S3_ENDPOINT`, `PGBASE_BACKUPS_S3_ACCESS_KEY`, `PGBASE_BACKUPS_S3_SECRET_KEY`, and optionally `PGBASE_BACKUPS_S3_PATH_STYLE=true`. These settings are independent from uploaded-file storage.

### Plain-http endpoints

The backup endpoint accepts `https://` and `http://`. Plain http stays supported so a private MinIO on the same host or Docker network keeps working. Over plain http, the access key ID and signed requests, every backup archive and every restore download cross the network **unencrypted**. Archives contain the whole database, including administrator password hashes and stored secrets. Anyone on the network path can read them. An active attacker can also swap an archive and its metadata, and restoring that archive runs its SQL (see [Restore trust model](backup-restore.md#restore-trust-model-and-database-role)).

PgBase does not refuse such an endpoint. It warns when the endpoint is `http://` and the host is not `localhost` or a loopback, private (RFC 1918 / IPv6 ULA) or link-local IP literal:

- the server logs a warning at startup;
- the Backup storage settings response carries `"plaintextEndpoint": true`, and the administrator page shows a warning under the endpoint field;
- `pgbase doctor` reports the `backup_endpoint_plaintext` **warning**. It reads the saved settings, or the `PGBASE_BACKUPS_S3_*` environment before any settings exist. The warning does not change `"ok"` or the exit code.

Hostnames are reported even when they resolve to a private address, such as the Compose service name `minio`. A name alone does not prove where traffic goes. If the path is a private network you control, you can accept the warning. Otherwise use `https://`, or address the service by a loopback or private IP literal so the configuration states the local path explicitly.

PgBase uploads an archive before publishing its metadata, so incomplete uploads are not listed or restorable. Downloads and restores verify the recorded archive size and SHA-256 digest while streaming. Managed applications persist backup settings in the project database; environment values seed new settings and do not overwrite existing saved settings. Use the Backup storage administrator page to change them. A destination change is rejected while the current repository still lists archives or has pending publications, so preserve or remove those archives and resolve interrupted work before switching. Job receipts and restore activation state continue to use the private local backup directory.

An interrupted publication keeps a durable database fence and therefore blocks
destination changes. Administrators can repair credentials for the same
destination. A remote repository outage leaves the application and Backup storage
settings available. PgBase logs the deferred recovery and retries in the
background. The Backup storage **Test** action also retries after a successful
probe. Recovery skips active publishers and promotes a receipt only when both
metadata and archive are readable. If the publisher lost its database session
while object storage work was still running, PgBase retains the incomplete fence
without deleting either key. To discard that failed backup ID, first stop or
quiesce every PgBase process that could still be publishing it, then delete the
exact backup ID through the administrator API. Quiescence is required because a stale remote upload cannot
be canceled reliably after its database session has already disappeared.
Archive objects carry an immutable PgBase ownership marker. Explicit recovery
refuses to remove an existing object without the matching format and backup ID,
so a UUID collision with an object owned by another application is preserved.
