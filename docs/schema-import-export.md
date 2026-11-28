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

`GET /api/admin/schema/types?lang=ts|dart` returns the same output to an administrator as a download (`lang` defaults to `ts`; any other value answers 400 `invalid_request` with `details.lang: ["unsupported"]`). The export tab of the Schema transfer page has TypeScript and Dart download buttons. They always cover the whole schema, including collections unticked in the export picker. The TypeScript administrator SDK exposes the endpoint as `schemaTypes("ts" | "dart")`.

Output is deterministic: collections and realms are sorted by name, fields keep their declared order, and no timestamp is embedded, so the same schema always produces the same bytes. Each collection or view gets a record type, each collection (not view) a create input type, and each auth realm a profile and profile input type. Type names are the PascalCase name plus `Record`, `Create`, `Profile` or `ProfileInput`; when two names collapse to the same identifier (`post_stats` and `post__stats`), the later one in name order gets a numeric suffix.

Field types follow the wire format, not the PostgreSQL column type:

| Field | Record value (TypeScript / Dart) | Notes |
| --- | --- | --- |
| `text`, `editor`, `uuid`, `password` | `string` / `String` | `text` with `allowedValues` is a string literal union in TypeScript |
| `jsonb` with `allowedValues` | `Array<"a" \| "b">` / `List<String>` | |
| `jsonb` | `unknown` / `JsonValue` | |
| `integer` | `number` / `int` | |
| `bigint` | `string` / `BigInt` | decimal string in records |
| `numeric` | `string` / `ExactDecimal` | exact decimal string in records |
| `boolean` | `boolean` / `bool` | |
| `timestamptz`, `autodate` | `string` / `DateTime` | RFC 3339 |
| `geoPoint` | `PgBaseGeoPoint` (`{lon, lat}`) | |
| `relation` single / multiple | `string` / `string[]` | record IDs; a multiple relation is never null |
| `file` | not in the record body | read attachments through the files API |

A field that is not `required` is `T | null` in a record; a `hidden` field is optional because only administrators receive it. Create inputs omit `autodate` and `file` fields; a field is optional on create when it is not required, has a default, or is a text field with an `autogeneratePattern`. A non-required field also accepts `null` on create to store no value, except `editor`, `geoPoint`, `jsonb` with `allowedValues` and multiple relation fields (and single relations with `minSelect`): the server rejects `null` for those with 422, so their create type is optional but not nullable. Leave them out instead. Collections with text record IDs accept an optional `id` on create. Auth realm profiles are different: numbers are exact JSON numbers rather than strings, unset attributes are absent rather than null, file fields are arrays of attachment IDs, and password attributes appear only in the input type.
