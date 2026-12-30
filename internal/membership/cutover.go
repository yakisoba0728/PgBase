package membership

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type cutoverCollection struct {
	id        uuid.UUID
	tableName string
}

func (s *Service) Cutover(ctx context.Context, proof FleetProof) (CutoverReceipt, error) {
	if err := s.ready(); err != nil {
		return CutoverReceipt{}, err
	}
	committed, err := s.beginCutover(ctx, proof)
	if err != nil {
		return CutoverReceipt{}, err
	}
	if committed != nil {
		return *committed, nil
	}
	return s.finishCutover(ctx)
}

func (s *Service) beginCutover(ctx context.Context, proof FleetProof) (*CutoverReceipt, error) {
	return runPinned(ctx, s, pgx.TxOptions{}, pinSchemaExclusive, func(tx pgx.Tx) (*CutoverReceipt, error) {
		if _, err := lockCutoverCollections(ctx, tx); err != nil {
			return nil, err
		}
		status, err := statusForUpdate(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("lock record membership capability: %w", err)
		}
		switch status.State {
		case StateDualWrite, StateReady:
			receipt, err := readCutoverReceipt(status)
			if err != nil {
				return nil, err
			}
			return &receipt, nil
		case StateCutover:
			if status.Generation < 1 || status.CutoverAt == nil {
				return nil, ErrInvalidState
			}
			return nil, nil
		case StateOff:
		default:
			return nil, ErrInvalidState
		}
		if err := requireState(status, StateOff, 4); err != nil || status.Generation != 0 ||
			status.MinimumWriterVersion != WriterA0 || status.CutoverAt != nil || status.ReadyAt != nil ||
			status.V5EnabledAt != nil || status.DecodeV4Until != nil || status.V4RetiredAt != nil {
			return nil, ErrInvalidState
		}
		cutoverAt, err := databaseTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if err := verifyFleetProof(ctx, tx, proof, WriterA, cutoverAt); err != nil {
			return nil, err
		}
		generation := status.Generation + 1
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability set
				state = 'cutover', generation = $1, minimum_writer_version = $2,
				cursor_issue_version = 4, cutover_at = $3, ready_at = null,
				v5_enabled_at = null, v4_decode_until = null, v4_retired_at = null,
				updated_at = $3 where singleton`, generation, WriterA, cutoverAt)
		return nil, rowsAffectedOne(tag, err, "start record membership cutover barrier")
	})
}

func (s *Service) finishCutover(ctx context.Context) (CutoverReceipt, error) {
	return runPinned(ctx, s, pgx.TxOptions{}, pinSchemaShared, func(tx pgx.Tx) (CutoverReceipt, error) {
		collections, err := lockCutoverCollections(ctx, tx)
		if err != nil {
			return CutoverReceipt{}, err
		}
		status, err := scanStatus(tx.QueryRow(ctx, capabilitySelect))
		if err != nil {
			return CutoverReceipt{}, err
		}
		if status.State == StateDualWrite || status.State == StateReady {
			return readCutoverReceipt(status)
		}
		if status.State != StateCutover || status.Generation < 1 || status.CutoverAt == nil ||
			status.MinimumWriterVersion != WriterA || status.CursorIssueVersion != 4 {
			return CutoverReceipt{}, ErrInvalidState
		}
		var totalRecords int64
		for _, collection := range collections {
			count, upperCreatedAt, upperID, err := cutoverSnapshot(ctx, tx, collection.tableName)
			if err != nil {
				return CutoverReceipt{}, err
			}
			if count > math.MaxInt64-totalRecords {
				return CutoverReceipt{}, ErrInvalidState
			}
			totalRecords += count
			tag, err := tx.Exec(ctx, `update pgbase_meta.collection_creation_counters
					set generation = $2, last_ordinal = $3, updated_at = $4
					where collection_id = $1`, collection.id, status.Generation, count, *status.CutoverAt)
			if err := rowsAffectedOne(tag, err, "initialize record creation counter"); err != nil {
				return CutoverReceipt{}, err
			}
			tag, err = tx.Exec(ctx, `update pgbase_meta.record_membership_backfills set
					generation = $2,
					state = 'backfilling',
					cutover_count = $3,
					cutover_last_created_at = $4,
					cutover_last_record_id = $5,
					checkpoint_created_at = null,
					checkpoint_record_id = null,
					last_assigned_ordinal = 0,
					validated_base_count = null,
					validated_sidecar_count = null,
					updated_at = $6,
					completed_at = null
					where collection_id = $1`,
				collection.id, status.Generation, count, upperCreatedAt, upperID, *status.CutoverAt)
			if err := rowsAffectedOne(tag, err, "initialize record membership backfill"); err != nil {
				return CutoverReceipt{}, err
			}
		}
		locked, err := statusForUpdate(ctx, tx)
		if err != nil {
			return CutoverReceipt{}, err
		}
		if locked.State != StateCutover || locked.Generation != status.Generation ||
			locked.CutoverAt == nil || !locked.CutoverAt.Equal(*status.CutoverAt) {
			return CutoverReceipt{}, ErrInvalidState
		}
		completedAt, err := databaseTime(ctx, tx)
		if err != nil {
			return CutoverReceipt{}, err
		}
		if _, err := tx.Exec(ctx, `update pgbase_meta.collection_creation_counters
				set updated_at = $1 where generation = $2`, completedAt, status.Generation); err != nil {
			return CutoverReceipt{}, fmt.Errorf("stamp record creation counters at cutover: %w", err)
		}
		if _, err := tx.Exec(ctx, `update pgbase_meta.record_membership_backfills
				set updated_at = $1 where generation = $2`, completedAt, status.Generation); err != nil {
			return CutoverReceipt{}, fmt.Errorf("stamp record membership backfills at cutover: %w", err)
		}
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability set
				state = 'dual_write', cutover_collection_count = $2,
				cutover_record_count = $3, updated_at = $1 where singleton`,
			completedAt, len(collections), totalRecords)
		if err := rowsAffectedOne(tag, err, "enable dual-write record membership"); err != nil {
			return CutoverReceipt{}, err
		}
		return CutoverReceipt{
			Generation: status.Generation, Collections: len(collections), Records: totalRecords,
			CutoverAt: *status.CutoverAt,
		}, nil
	})
}

func readCutoverReceipt(status Status) (CutoverReceipt, error) {
	if status.Generation < 1 || status.CutoverAt == nil ||
		status.cutoverCollections == nil || status.cutoverRecords == nil ||
		(status.State != StateDualWrite && status.State != StateReady) {
		return CutoverReceipt{}, ErrInvalidState
	}
	collections := int(*status.cutoverCollections)
	if collections < 0 || int64(collections) != *status.cutoverCollections || *status.cutoverRecords < 0 {
		return CutoverReceipt{}, ErrInvalidState
	}
	return CutoverReceipt{
		Generation: status.Generation, Collections: collections, Records: *status.cutoverRecords,
		CutoverAt: *status.CutoverAt,
	}, nil
}

func lockCutoverCollections(ctx context.Context, tx pgx.Tx) ([]cutoverCollection, error) {
	rows, err := tx.Query(ctx, `select counters.collection_id, collections.table_name
		from pgbase_meta.collection_creation_counters as counters
		join pgbase_meta.collections as collections on collections.id = counters.collection_id
		order by counters.collection_id for update of counters`)
	if err != nil {
		return nil, fmt.Errorf("lock record creation counters: %w", err)
	}
	defer rows.Close()
	collections := make([]cutoverCollection, 0)
	for rows.Next() {
		var collection cutoverCollection
		if err := rows.Scan(&collection.id, &collection.tableName); err != nil {
			return nil, fmt.Errorf("scan record creation counter: %w", err)
		}
		if collection.id == uuid.Nil || collection.tableName == "" {
			return nil, ErrInvalidState
		}
		collections = append(collections, collection)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate record creation counters: %w", err)
	}
	rows.Close()
	var collectionCount int
	if err := tx.QueryRow(ctx, `select count(*) from pgbase_meta.collections`).Scan(&collectionCount); err != nil {
		return nil, fmt.Errorf("count collections for membership cutover: %w", err)
	}
	if collectionCount != len(collections) {
		return nil, ErrMembershipDrift
	}
	return collections, nil
}

func cutoverSnapshot(ctx context.Context, tx pgx.Tx, tableName string) (int64, *time.Time, *uuid.UUID, error) {
	table := pgx.Identifier{"app", tableName}.Sanitize()
	var count int64
	if err := tx.QueryRow(ctx, `select count(*) from `+table).Scan(&count); err != nil {
		return 0, nil, nil, fmt.Errorf("count cutover records: %w", err)
	}
	if count == 0 {
		return 0, nil, nil, nil
	}
	var createdAt time.Time
	var recordID uuid.UUID
	if err := tx.QueryRow(ctx, `select created_at, id from `+table+
		` order by created_at desc, id desc limit 1`).Scan(&createdAt, &recordID); err != nil {
		return 0, nil, nil, fmt.Errorf("read cutover upper record: %w", err)
	}
	createdAt = createdAt.UTC()
	return count, &createdAt, &recordID, nil
}
