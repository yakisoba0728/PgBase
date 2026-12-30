# Schema import and export

PgBase exports a portable `pgbase.schema/v1` JSON document from the administrator API. The document contains logical collection and field names, field constraints and presentation metadata, relation targets by collection name, compound indexes, declarative or SQL view definitions, public-user access, and typed record rules. It omits database UUIDs, physical identifiers, timestamps, and policy revisions.

View entries include a portable `dependsOn` name list. Import topologically orders those entries and rejects dependency cycles, so an export remains importable even when alphabetical order puts a dependent SQL view before its source view.

`GET /api/admin/schema/export` reads the catalog, access gates, and rules in one repeatable-read snapshot. `POST /api/admin/schema/import/preview` validates a document and returns its checksum, base schema version, policy checksum, and ordered DDL preview. Preview executes tentative DDL under a savepoint and rolls it back, which validates dependencies between newly imported collections and views without changing the database.

Import merges by default: when `deleteMissing` is omitted or `false`, omitted collections remain unchanged. Existing fields and indexes omitted from an imported collection remain unchanged even when `deleteMissing` is `true`. Existing fields match by name; a conflicting type is rejected, and portable import does not infer renames. This preserves record data and prevents a partial document from silently deleting columns.

Setting `deleteMissing: true` plans deletion only of catalog collections absent from the document's `collections` array. Preview orders those deletions by dependency and rejects the import if references prevent a valid deletion order. Omitting a system collection, or omitting any existing auth realm from `authCollections`, also rejects the import; these protected objects are not deleted. Approved collection deletions and other imported changes use the same guarded transaction.

Existing declarative views can receive the same named projection, filter, and field-presentation updates supported by the collection plan/apply API. The import planner infers the updated fields from the named source and preserves the view collection identity and matching field identities. When the source, projection, and filter are unchanged, presentation-only changes update catalog metadata without replacing the PostgreSQL view, so dependent views remain valid. Definition changes still validate the replacement against the current dependency graph and PostgreSQL before approval; a dependent view that prevents replacement rejects preview without changing the database. Existing SQL views can receive a new SQL definition through import.

Declarative views inherit access and record rules from their source. Their exported policy fields use inert defaults (`userAccess: false` and owner rules), including when older installations contain ignored view-specific policy rows. Import accepts these defaults without storing view-specific policies and rejects enabled access or custom rule overrides on a declarative view. Edit the source collection's policy instead; SQL views keep independent policies.

Apply requires the exact preview `baseVersion`, `checksum`, document, `PgBase-Operation-ID`, and `Idempotency-Key`. PgBase re-locks and reloads the catalog and policy state, repeats inspection, then applies every DDL and metadata write in one transaction. The durable import operation row makes a retry with the same identity return the committed result after a lost response. Any validation or DDL failure rolls the whole import back.

The TypeScript administrator SDK offers object and raw JSON variants. The object API is limited to values JavaScript can represent precisely. `exportSchemaJSON()` followed by `previewSchemaImportJSON()` returns an `ApprovedSchemaImportPlan` that privately snapshots the exact JSON and reuses those bytes in `applySchemaImport()`, preserving integers outside JavaScript's safe range. Keep that approved plan object intact through apply; spreading or reconstructing it falls back to the object API contract.

`GET /api/admin/schema/import/operations/{id}` recovers the owner-scoped durable status after reconnecting. The administrator page retains the pending operation ID for the browser session and checks it again after reload.
An operation reports `running` only while its exact per-operation advisory lock is held. A claim left behind before execution reports `unknown`; retrying the original body and identity safely resumes it.
Status responses can omit `version` and `applied` until those values are known; the TypeScript `SchemaImportResult` models both fields as optional.

Unknown JSON members are rejected by the HTTP decoder. Unsupported field types or options produce validation errors instead of being omitted from the import.

The administrator UI schema transfer page can download an export, preview pasted JSON, review the affected collections and statement counts, and apply the approved preview.

## Generated client types

The same canonical document drives record type generation for the SDKs, so the types follow every rename, type change and new collection in the schema:

```sh
pgbase schema types --lang ts --out src/pgbase-types.ts       # reads the live schema
pgbase schema types --lang dart --out lib/pgbase_types.dart
pgbase schema types --lang ts --schema pgbase-schema.json     # from an export, no database
```

Without `--out` the declarations go to standard output; `--out` writes the file and prints its path. `--schema FILE` (or `-` for standard input) reads an exported document instead of connecting, which suits CI checks that regenerate the file and fail on a diff. Without `--schema` the command needs the usual database configuration (`PGBASE_DATABASE_URL` and the rest of the server environment). An unknown language, an unreadable document or an unsupported field type exits with status 2.

The CLI accepts a single UTF-8 JSON document with or without a leading byte order mark, including files with Windows line endings. Use different files for `--schema` and `--out`. An explicitly empty file argument is an error. Use `-` for standard input or output. Never redirect output over the input with `>`. The shell can truncate the file before PgBase starts.

For a regular file, `--out` writes and syncs a temporary file in the destination directory before replacing the previous output. A failed write leaves the previous file intact. The directory must be writable. On Windows, close any program that locks the destination and avoid redirecting standard output to the same file as `--out`.

`GET /api/admin/schema/types?lang=ts|dart` returns the same output to an administrator as a download (`lang` defaults to `ts`; any other value answers 400 `invalid_request` with `details.lang: ["unsupported"]`). The export tab of the Schema transfer page has TypeScript and Dart download buttons. They always cover the whole schema, including collections unticked in the export picker. The TypeScript administrator SDK exposes the endpoint as `schemaTypes("ts" | "dart")`.

Output is deterministic: collections and realms are sorted by name, fields keep their declared order, and no timestamp is embedded, so the same schema always produces the same bytes. Each collection or view gets a record type, each collection (not view) a create input type, and each auth realm a profile and profile input type. Type names are the PascalCase name plus `Record`, `Create`, `Profile` or `ProfileInput`; when two names collapse to the same identifier (`post_stats` and `post__stats`), the later one in name order gets a numeric suffix.

Field types follow the wire format, not the PostgreSQL column type:

| Field | Record value (TypeScript / Dart) | Notes |
| --- | --- | --- |
| `text`, `editor`, `uuid`, `password` | `string` / `String` | `text` with `allowedValues` is a string literal union in TypeScript |
| `jsonb` with `allowedValues` | `Array<"a" \| "b">` / `List<String>` | |
| `jsonb` | `unknown` / `JsonValue` | A required JSONB value may contain JSON `null`. Dart preserves it as `JsonNull`. |
| `integer` | `number` / `int` | |
| `bigint` | `string` / `BigInt` | decimal string in records |
| `numeric` | `string` / `ExactDecimal` | exact decimal string in records |
| `boolean` | `boolean` / `bool` | |
| `timestamptz`, `autodate` | `string` / `DateTime` | RFC 3339 |
| `geoPoint` | `PgBaseGeoPoint` (`{lon, lat}`) | |
| `relation` single | `string \| null` / `String?` | The server returns `null` when the related record is unavailable to the caller, even for a required relation. |
| `relation` multiple | `string[]` / `List<String>` | An array of visible record IDs, possibly empty. |
| `file` | not in the record body | read attachments through the files API |

Most fields that are not `required` are `T | null` in a record. A `hidden` field is optional because only administrators receive it. Create inputs omit `autodate` and `file` fields. A field is optional on create when it is not required, has a default, or is a text field with an `autogeneratePattern`. A non-required field also accepts `null` on create to store no value, except `editor`, `geoPoint`, multiple relations and single relations with a positive `minSelect`. Leave those fields out to avoid a 422 response. For text record IDs, supply `id` unless the collection generates one.

In auth realm profiles, numbers are exact JSON numbers, unset attributes are absent, file fields are arrays of attachment IDs, and password attributes appear only in the input type. A single relation in a profile can return `null` under the same visibility rules as a record. Required relations still require an ID on creation.

## Record data

Schema import and export move collection definitions only. To move the records of one collection, use the administrator records view. **Export** writes a JSON array of records with exact values: ids, `bigint` and `numeric` values are strings, and JSONB numbers keep every digit. **Import** reads that same file back into a collection. No full-database backup restore is needed.

For an optional multi-select field (`jsonb` with `allowedValues`), importing an explicit `null` clears the selection to SQL NULL, even if the field has a default. Omitting the field uses the default on creation and preserves the current value on update. An array, including `[]`, must satisfy the field's selection limits.

The importer accepts UTF-8, UTF-16LE and UTF-16BE. UTF-16 files must start with a byte order mark. The browser rejects undecodable bytes and checks the whole file before sending anything. Every row must be an object. UUIDs are compared in lowercase. Text IDs are case-sensitive and must satisfy the collection's length limits and naming rules. Supply an ID on every row if the collection cannot generate one. Duplicate IDs, unknown fields and incompatible value types are listed by row and field. The server checks custom ID patterns when it processes the batch.

These keys are left out of every request and listed in the preview:

- The server sets `created_at` and `updated_at` and computes relation expansions. A legacy collection with a stored field named `expand` keeps that field.
- `autodate` fields: they are read-only.
- Password fields: an export holds only an empty placeholder, so auth records whose password is required are refused.
- File fields: version 1 does not import attachments. Upload them again after the import.

Relations are written as the raw ids in the file, so the target records must already exist. Import the target collection first.

There are two modes:

- **Create** sends `POST /api/v1/collections/{name}/records` per row and keeps the row's id when it has one. Every create carries an `Idempotency-Key` made from a random prefix for this open dialog and the row number. The server keeps each successful result for 24 hours. An id that already exists refuses its chunk with `409 record_id_conflict`.
- **Upsert by id** sends `PUT /api/v1/collections/{name}/records/{id}`. When the id exists, PgBase updates that record with the fields in the file. Otherwise it creates the record with that id. Every row needs an id.

Rows go through the administrator batch endpoint (`POST /api/v1/collections/batch?fields=id`, generic `requests` envelope). Chunks are sized by the runtime `batch.maxRequests` setting and by the JSON batch body cap, which is the smaller of `batch.maxBodyBytes` and 48 MiB plus 4 KiB (a larger `batch.maxBodyBytes` applies only to multipart batches). Import needs Batch turned on. Each chunk commits or rolls back as a whole, and the import stops at the first refused chunk. Every row before that chunk is saved and no row after it is sent.

Choose the mode and **Start at row** before starting. They stay fixed for the current run. The report shows the chunk's row range, the error code and any per-field codes. The server does not say which row in a chunk failed. When the server confirms it refused the batch, you can take either action.

- Fix the file, open it again and set **Start at row** to the first refused row.
- Skip the chunk and continue. **Download skipped rows** then saves the skipped rows in export format, so you can fix them and import them later.

If the response was lost, the batch may already have committed. The dialog keeps the affected rows separate and prevents skipping them. For **Create**, retry within 24 hours in the same dialog to reuse the original request keys. After that window, the dialog blocks retries of unconfirmed creates. Check which rows were saved before opening the file again. Reopening generates fresh keys and can duplicate records. For **Upsert by id**, check the records first because retrying updates already saved rows.

If the server's batch limits change, choose **Refresh batch limits**. Retrying a smaller batch keeps the remaining unconfirmed rows in the report. Rows already saved are excluded from the new size check.

**Stop** lets the chunk in flight finish and then reports the row to resume from. After an import, the collection's record lists reload. Files of up to 64 MiB are accepted, the most an export writes. There is no CLI or SDK helper for record import. A script can follow the same batch contract (see [Public API](public-api.md)).
