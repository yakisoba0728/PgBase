package recordops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// errRevisionChanged keeps the single-record contract: a revision the kernel
// did not observe cannot be advanced or removed, and the mutation aborts
// rather than committing an artifact set that disagrees with the row.
var errRevisionChanged = errors.New("record revision changed outside the transaction kernel")

var errArtifactCountMismatch = errors.New("record artifact batch wrote an unexpected row count")

type artifactRow struct {
	ownerID            *uuid.UUID
	eventID            uuid.UUID
	recordID           uuid.UUID
	previousVersion    *int64
	newVersion         int64
	previousETag       string
	newETag            string
	changedFields      []string
	changes            map[string]any
	tombstone          bool
	idempotencyKeyHash []byte
	compatibility      Compatibility
	validator          []byte
	revisionPresent    bool
	requestContext     *accessrule.RequestContext
}

// artifactBatch is every row one collection contributes to one operation of a
// mutation. Row order is load-bearing: record_audit_events.sequence is an
// identity column assigned in insert order, and consumers replay a request's
// events by it.
type artifactBatch struct {
	collection    schema.Collection
	operation     string
	schemaVersion int64
	schemaDigest  [32]byte
	rows          []artifactRow
	// ruleChecked skips the post-write rule check below. It marks a create
	// batch whose create rule the caller already evaluated on an unchanged view
	// of the same rows (see Service.Create), and the derived updates of a delete
	// closure, whose update rule authorizeDeleteClosure evaluated on each
	// survivor before its relation was cleared. A direct PATCH leaves it unset:
	// its update rule must hold both before and after the write.
	ruleChecked bool
}

// commitMutation writes the revision, audit and outbox artifacts of one
// mutation. Every statement is set-based per collection and operation and
// verifies its own affected-row count, so a cascade closure of up to 10,000
// records costs a fixed number of statements per collection instead of four
// per record.
func commitMutation(
	ctx context.Context,
	tx pgx.Tx,
	catalog schema.Catalog,
	principal Principal,
	requestID string,
	inputHash []byte,
	batches ...artifactBatch,
) error {
	return commitMutationThen(ctx, tx, catalog, principal, requestID, inputHash, nil, batches...)
}

// commitMutationThen is commitMutation followed by the caller's own trailing
// writes. Each batch's audit, revision and outbox inserts, and after the last
// batch the trailing writes, travel as one pipelined round trip. A batch's
// writes land before the next batch's rule check and owner capture read, since
// a revision delete cascades to the ownership rows that capture reads.
func commitMutationThen(
	ctx context.Context,
	tx pgx.Tx,
	catalog schema.Catalog,
	principal Principal,
	requestID string,
	inputHash []byte,
	then func(*writePipeline) error,
	batches ...artifactBatch,
) error {
	var pipeline writePipeline
	for _, batch := range batches {
		if len(batch.rows) == 0 {
			continue
		}
		if err := pipeline.flush(ctx, tx); err != nil {
			return err
		}
		if (principal.Kind == PrincipalUser || principal.Kind == identity.Anonymous) && batch.operation != "delete" && !batch.ruleChecked {
			if batch.rows[0].requestContext != nil {
				ids := make([]uuid.UUID, len(batch.rows))
				for i, row := range batch.rows {
					ids[i] = row.recordID
				}
				allowed, err := allowsWriteRecords(ctx, tx, catalog, policyCollection(batch.collection), principal, batch.operation, ids, batch.operation == "create", batch.rows[0].requestContext)
				if err != nil {
					return err
				}
				if !allowed {
					return recordaccess.ErrDenied
				}
			} else {
				ids := make([]uuid.UUID, len(batch.rows))
				for index, row := range batch.rows {
					ids[index] = row.recordID
				}
				allowed, err := allowsWriteRecords(ctx, tx, catalog, policyCollection(batch.collection), principal, batch.operation, ids, batch.operation == "create", nil)
				if err != nil {
					return err
				}
				if !allowed {
					return recordaccess.ErrDenied
				}
			}
		}
		if err := beforeMutationHooks(ctx, principal, batch); err != nil {
			return err
		}
		if err := captureOutboxOwners(ctx, tx, principal, batch); err != nil {
			return err
		}
		if err := writeAuditBatch(&pipeline, principal, requestID, inputHash, batch); err != nil {
			return pipeline.flushBefore(ctx, tx, err)
		}
		if err := writeRevisionBatch(&pipeline, batch); err != nil {
			return pipeline.flushBefore(ctx, tx, err)
		}
		if err := writeOutboxBatch(ctx, tx, catalog, batch, &pipeline); err != nil {
			return pipeline.flushBefore(ctx, tx, err)
		}
	}
	if then != nil {
		if err := then(&pipeline); err != nil {
			return pipeline.flushBefore(ctx, tx, err)
		}
	}
	return pipeline.flush(ctx, tx)
}

func writeAuditBatch(
	pipeline *writePipeline,
	principal Principal,
	requestID string,
	inputHash []byte,
	batch artifactBatch,
) error {
	count := len(batch.rows)
	eventIDs := make([]uuid.UUID, count)
	recordIDs := make([]uuid.UUID, count)
	previousVersions := make([]*int64, count)
	newVersions := make([]int64, count)
	previousETags := make([]*string, count)
	newETags := make([]*string, count)
	changedFields := make([]string, count)
	idempotencyHashes := make([][]byte, count)
	compatibilities := make([]string, count)
	for index, row := range batch.rows {
		encoded, err := json.Marshal(nonNilFields(row.changedFields))
		if err != nil {
			return fmt.Errorf("encode changed record fields: %w", err)
		}
		eventIDs[index] = row.eventID
		recordIDs[index] = row.recordID
		previousVersions[index] = row.previousVersion
		newVersions[index] = row.newVersion
		previousETags[index] = optionalText(row.previousETag)
		newETags[index] = optionalText(row.newETag)
		changedFields[index] = string(encoded)
		idempotencyHashes[index] = row.idempotencyKeyHash
		compatibilities[index] = "none"
		if row.compatibility != CompatibilityNone {
			compatibilities[index] = string(row.compatibility)
		}
	}
	pipeline.queue(`INSERT INTO pgbase_meta.record_audit_events
		(event_id, actor_kind, actor_id, request_id, collection_id, collection_name,
		 record_id, operation, schema_version, schema_digest, previous_version,
		 new_version, previous_etag, new_etag, changed_fields, input_hash,
		 idempotency_key_hash, compatibility, committed_at)
		SELECT event_id, $1, $2, $3, $4, $5, record_id, $6, $7, $8, previous_version,
			new_version, previous_etag, new_etag,
			array(select jsonb_array_elements_text(changed_fields::jsonb)), $9,
			idempotency_key_hash, compatibility, transaction_timestamp()
		FROM unnest($10::uuid[], $11::uuid[], $12::bigint[], $13::bigint[], $14::text[],
			$15::text[], $16::text[], $17::bytea[], $18::text[])
			AS rows(event_id, record_id, previous_version, new_version, previous_etag,
				new_etag, changed_fields, idempotency_key_hash, compatibility)`,
		expectAffected(count, errArtifactCountMismatch),
		string(principal.Kind), principal.ID, requestID, batch.collection.ID, batch.collection.Name,
		batch.operation, batch.schemaVersion, batch.schemaDigest[:], inputHash,
		eventIDs, recordIDs, previousVersions, newVersions, previousETags,
		newETags, changedFields, idempotencyHashes, compatibilities)
	return nil
}

// writeRevisionBatch keeps the per-record optimistic guard of the single-row
// writer: every mutation advances a record exactly one version, so the stored
// version the upsert requires is EXCLUDED.version - 1. A row whose revision
// changed outside this transaction is simply not written and the affected-row
// count reports it.
func writeRevisionBatch(pipeline *writePipeline, batch artifactBatch) error {
	if batch.operation == "delete" {
		deleteRevisionBatch(pipeline, batch)
		return nil
	}
	count := len(batch.rows)
	recordIDs := make([]uuid.UUID, count)
	newVersions := make([]int64, count)
	validators := make([][]byte, count)
	eventIDs := make([]uuid.UUID, count)
	for index, row := range batch.rows {
		if len(row.validator) != 32 {
			return errors.New("invalid record revision validator")
		}
		recordIDs[index] = row.recordID
		newVersions[index] = row.newVersion
		validators[index] = row.validator
		eventIDs[index] = row.eventID
	}
	pipeline.queue(`INSERT INTO pgbase_meta.record_revisions
		(collection_id, record_id, version, validator, last_event_id, updated_at)
		SELECT $1, record_id, version, validator, last_event_id, transaction_timestamp()
		FROM unnest($2::uuid[], $3::bigint[], $4::bytea[], $5::uuid[])
			AS rows(record_id, version, validator, last_event_id)
		ON CONFLICT (collection_id, record_id) DO UPDATE SET
			version = EXCLUDED.version,
			validator = EXCLUDED.validator,
			last_event_id = EXCLUDED.last_event_id,
			updated_at = EXCLUDED.updated_at
		WHERE pgbase_meta.record_revisions.version = EXCLUDED.version - 1`,
		expectAffected(count, errRevisionChanged),
		batch.collection.ID, recordIDs, newVersions, validators, eventIDs)
	return nil
}

func deleteRevisionBatch(pipeline *writePipeline, batch artifactBatch) {
	recordIDs := make([]uuid.UUID, 0, len(batch.rows))
	versions := make([]int64, 0, len(batch.rows))
	for _, row := range batch.rows {
		if !row.revisionPresent {
			continue
		}
		recordIDs = append(recordIDs, row.recordID)
		versions = append(versions, *row.previousVersion)
	}
	if len(recordIDs) == 0 {
		return
	}
	pipeline.queue(`DELETE FROM pgbase_meta.record_revisions
		USING unnest($2::uuid[], $3::bigint[]) AS rows(record_id, version)
		WHERE pgbase_meta.record_revisions.collection_id = $1
			AND pgbase_meta.record_revisions.record_id = rows.record_id
			AND pgbase_meta.record_revisions.version = rows.version`,
		expectAffected(len(recordIDs), errRevisionChanged),
		batch.collection.ID, recordIDs, versions)
}

// writeOutboxBatch's identity projection reads record_identities, which the
// queued audit and revision writes and their triggers never touch.
func writeOutboxBatch(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, batch artifactBatch, pipeline *writePipeline) error {
	count := len(batch.rows)
	eventIDs := make([]uuid.UUID, count)
	recordIDs := make([]uuid.UUID, count)
	versions := make([]int64, count)
	envelopes := make([]string, count)
	owners := make([]*uuid.UUID, count)
	snapshots := make([]string, count)
	publicRecords := make([]map[string]any, count)
	for index, row := range batch.rows {
		publicRecords[index] = cloneRecordData(row.changes)
	}
	if err := recordidentity.New(nil).Project(ctx, tx, catalog, batch.collection, publicRecords...); err != nil {
		return err
	}
	for index, row := range batch.rows {
		relations, err := outboxRelationSnapshot(batch.collection, row.changes)
		if err != nil {
			return err
		}
		envelope, err := json.Marshal(outboxEnvelope{
			Relations:    relations,
			PublicRecord: publicOutboxRecord(batch.collection, publicRecords[index]),
			Version:      outboxEnvelopeVersion, EventID: row.eventID, CollectionID: batch.collection.ID,
			CollectionName: batch.collection.Name, RecordID: row.recordID, Operation: batch.operation,
			RecordVersion: row.newVersion, Changes: mutationChanges(row.changes, row.changedFields),
			Tombstone: row.tombstone,
		})
		if err != nil {
			return fmt.Errorf("encode record outbox event: %w", err)
		}
		eventIDs[index] = row.eventID
		recordIDs[index] = row.recordID
		versions[index] = row.newVersion
		envelopes[index] = string(envelope)
		owners[index] = row.ownerID
		snapshot, err := outboxSnapshot(batch.collection, row.changes)
		if err != nil {
			return err
		}
		snapshots[index] = string(snapshot)
	}
	pipeline.queue(`INSERT INTO pgbase_meta.record_outbox
		(event_id, topic, collection_id, collection_name, record_id, operation,
		 record_version, envelope, created_at, owner_user_id, record_snapshot)
		SELECT event_id, 'record.mutation.v1', $1, $2, record_id, $3, record_version,
			envelope::jsonb, transaction_timestamp(), owner_user_id, record_snapshot::jsonb
		FROM unnest($4::uuid[], $5::uuid[], $6::bigint[], $7::text[], $8::uuid[], $9::text[])
			AS rows(event_id, record_id, record_version, envelope, owner_user_id, record_snapshot)`,
		expectAffected(count, errArtifactCountMismatch),
		batch.collection.ID, batch.collection.Name, batch.operation,
		eventIDs, recordIDs, versions, envelopes, owners, snapshots)
	return nil
}

// readRevisionBatch reads one collection's stored revisions in a single query.
// A record with no revision row is legacy data an older build wrote and is
// reported by its absence, exactly like the single-record reader.
func readRevisionBatch(
	ctx context.Context,
	tx pgx.Tx,
	collectionID uuid.UUID,
	recordIDs []uuid.UUID,
) (map[uuid.UUID]storedRevision, error) {
	revisions := make(map[uuid.UUID]storedRevision, len(recordIDs))
	if len(recordIDs) == 0 {
		return revisions, nil
	}
	rows, err := tx.Query(ctx, `SELECT record_id, version, validator FROM pgbase_meta.record_revisions
		WHERE collection_id = $1 AND record_id = ANY($2::uuid[])`, collectionID, recordIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var recordID uuid.UUID
		var revision storedRevision
		if err := rows.Scan(&recordID, &revision.version, &revision.validator); err != nil {
			return nil, err
		}
		if revision.version < 1 || len(revision.validator) != 32 {
			return nil, errors.New("invalid record revision state")
		}
		revisions[recordID] = revision
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return revisions, nil
}

type storedRevision struct {
	version   int64
	validator []byte
}

// readRecordBatch reads one collection's base rows and hydrates all multiple
// relations in one bounded query.
func readRecordBatch(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection,
	ids []uuid.UUID, budget *deleteReadBudget,
) (map[uuid.UUID]map[string]any, error) {
	if budget == nil || budget.bytes < 0 || budget.rows < 0 || budget.fields < 0 {
		return nil, schema.ErrConflict
	}
	if len(ids) == 0 {
		return map[uuid.UUID]map[string]any{}, nil
	}
	if err := chargeDeleteRelationShape(collection, len(ids), budget); err != nil {
		return nil, err
	}
	table := quotedRecordCollection(collection)
	var baseBytes int64
	if err := tx.QueryRow(ctx, `WITH RECURSIVE requested(ids) AS (
		SELECT coalesce(pg_catalog.array_agg(id ORDER BY id), '{}'::pg_catalog.uuid[]) FROM `+table+`
		WHERE id = any($1::pg_catalog.uuid[])
	), measured(position, bytes) AS (
		VALUES (0, 0::bigint) UNION ALL SELECT measured.position + 1,
			measured.bytes + pg_catalog.octet_length(pg_catalog.to_jsonb(record_row)::pg_catalog.text)
		FROM measured CROSS JOIN requested JOIN `+table+` AS record_row
			ON record_row.id = requested.ids[measured.position + 1]
		WHERE measured.position < pg_catalog.cardinality(requested.ids) AND measured.bytes <= $2
	) SELECT coalesce(pg_catalog.max(bytes), 0) FROM measured`, ids, budget.bytes).Scan(&baseBytes); err != nil {
		return nil, err
	}
	if baseBytes > budget.bytes {
		return nil, deleteReadBudgetError()
	}
	budget.bytes -= baseBytes
	records, err := relation.ReadRecords(ctx, tx, collection, ids, func(row pgx.Row) (map[string]any, error) {
		return query.EncodeRecord(collection, row)
	})
	if err != nil {
		return nil, normalizeRelationError(query.NormalizeRecordError(err))
	}
	if len(records) != len(ids) {
		return nil, schema.ErrConflict
	}
	bindings, err := bindRecordRelations(catalog, collection)
	if err != nil {
		return nil, err
	}
	if bindings.HasMultiple() {
		used, err := bindings.HydrateBounded(ctx, tx, ids, records, int(budget.rows))
		if errors.Is(err, relation.ErrHydrationBudgetExceeded) {
			return nil, deleteReadBudgetError()
		}
		if err != nil {
			return nil, normalizeRelationError(err)
		}
		budget.rows -= int64(used)
	}
	return records, nil
}

func chargeDeleteRelationShape(collection schema.Collection, records int, budget *deleteReadBudget) error {
	var fields, bytes int64
	for _, field := range collection.Fields {
		if field.Relation != nil && field.Relation.Cardinality == schema.RelationMultiple {
			fields++
			bytes += int64(len(field.Name) + 6) // comma, quoted key, colon, and []
		}
	}
	if fields > budget.fields || bytes > 0 && int64(records) > budget.bytes/bytes {
		return deleteReadBudgetError()
	}
	budget.fields -= fields
	budget.bytes -= bytes * int64(records)
	return nil
}

func deleteReadBudgetError() error {
	return &query.ValidationError{Details: []query.ValidationDetail{{Field: "id", Code: "relation_delete_budget_exceeded"}}}
}

func expectRows(tag pgconn.CommandTag, want int, mismatch error) error {
	if tag.RowsAffected() != int64(want) {
		return mismatch
	}
	return nil
}

func optionalText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func nonNilFields(fields []string) []string {
	if fields == nil {
		return []string{}
	}
	return fields
}

// Snapshot keys use physical column names so PostgreSQL can reconstruct a
// typed row for current rule evaluation after the source row is deleted.
func outboxSnapshot(collection schema.Collection, data map[string]any) ([]byte, error) {
	if data == nil {
		return []byte("null"), nil
	}
	snapshot := map[string]any{"id": data["id"], "created_at": data["created_at"], "updated_at": data["updated_at"]}
	for _, field := range collection.Fields {
		if field.Type == schema.TypeFile || field.Type == schema.TypeRelation {
			continue
		}
		snapshot[field.ColumnName] = data[field.Name]
	}
	return json.Marshal(snapshot)
}

func publicOutboxRecord(collection schema.Collection, data map[string]any) map[string]any {
	record := map[string]any{"id": data["id"], "created_at": data["created_at"], "updated_at": data["updated_at"]}
	for _, field := range collection.Fields {
		if field.Type != schema.TypeFile {
			if value, ok := data[field.Name]; ok {
				record[field.ColumnName] = value
			}
		}
	}
	return record
}

func outboxRelationSnapshot(collection schema.Collection, data map[string]any) (map[uuid.UUID]recordartifact.RelationSnapshot, error) {
	result := make(map[uuid.UUID]recordartifact.RelationSnapshot)
	for _, field := range collection.Fields {
		if field.Type != schema.TypeRelation || field.Relation == nil {
			continue
		}
		value, present := data[field.Name]
		if !present {
			continue
		}
		var values []string
		switch typed := value.(type) {
		case nil:
		case string:
			values = []string{typed}
		case []string:
			values = typed
		case []any:
			for _, item := range typed {
				text, ok := item.(string)
				if !ok {
					return nil, errors.New("invalid outbox relation identity")
				}
				values = append(values, text)
			}
		default:
			return nil, errors.New("invalid outbox relation identity")
		}
		ids := make([]uuid.UUID, len(values))
		for index, value := range values {
			id, err := uuid.Parse(value)
			if err != nil || id == uuid.Nil || id.String() != value {
				return nil, errors.New("invalid outbox relation identity")
			}
			ids[index] = id
		}
		result[field.ID] = recordartifact.RelationSnapshot{Cardinality: field.Relation.Cardinality, TargetCollectionID: field.Relation.TargetCollectionID, IDs: ids}
	}
	return result, nil
}
