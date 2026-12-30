package usermigrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (r *Runner) History(ctx context.Context) ([]HistoryEntry, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("user migration pool is nil")
	}
	applied, err := r.applied(ctx, r.pool)
	if err != nil {
		return nil, err
	}
	return r.historyEntries(applied), nil
}

func (r *Runner) historyEntries(applied map[string]storedEntry) []HistoryEntry {
	// The source manifest is already sorted. Retired rows never introduce
	// pending source entries or affect the gap calculation.
	entries := make([]HistoryEntry, 0, len(r.migrations))
	seenPending := false
	for _, migration := range r.migrations {
		stored, inHistory := applied[migration.ID]
		revision := migration.Revision
		entry := stored.historyEntry(migration.ID)
		entry.SourceRevision = &revision
		switch {
		case !inHistory:
			entry.State = HistoryPending
			seenPending = true
		case !bytes.Equal(migration.Revision[:], stored.revision):
			entry.State = HistoryChecksumMismatch
		case seenPending:
			entry.State = HistorySourceGap
		default:
			entry.State = HistoryApplied
		}
		entries = append(entries, entry)
	}
	return r.appendRetired(entries, applied)
}

// Cleanup uses the same source-absent rows, copied metadata and ordering
// as the normal history report.
func (r *Runner) appendRetired(entries []HistoryEntry, applied map[string]storedEntry) []HistoryEntry {
	initial := len(entries)
	for id, stored := range applied {
		if _, exists := r.indexByID[id]; exists {
			continue
		}
		entry := stored.historyEntry(id)
		entry.State = HistoryOnly
		entries = append(entries, entry)
	}
	if len(entries) > initial {
		slices.SortFunc(entries, func(a, b HistoryEntry) int { return strings.Compare(a.ID, b.ID) })
	}
	return entries
}

func (stored storedEntry) historyEntry(id string) HistoryEntry {
	return HistoryEntry{
		ID: id, AppliedRevision: append([]byte(nil), stored.revision...),
		AppliedAt: stored.appliedAt, ExecutionMS: stored.executionMS,
	}
}

func (migration Migration) entry(stored storedEntry, applied bool) Entry {
	return Entry{
		ID: migration.ID, Revision: migration.Revision, Applied: applied,
		AppliedAt: stored.appliedAt, ExecutionMS: stored.executionMS,
	}
}

// CleanupHistory removes only source-absent applied history rows. It is an
// explicit operator recovery action for intentionally retired migration source;
// it never adopts source, executes callbacks, or alters the schema-version
// ledger. DryRun returns the exact ordered rows that a real cleanup would
// remove. The regular HistorySync adoption semantics remain unchanged.
func (r *Runner) CleanupHistory(ctx context.Context, dryRun bool) (HistoryCleanup, error) {
	if r == nil || r.pool == nil {
		return HistoryCleanup{}, errors.New("user migration pool is nil")
	}
	result := HistoryCleanup{DryRun: dryRun}
	err := r.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockMigrationWriters(ctx, tx); err != nil {
			return err
		}
		applied, err := r.applied(ctx, tx)
		if err != nil {
			return err
		}
		result.Entries = r.appendRetired([]HistoryEntry{}, applied)
		if dryRun {
			return nil
		}
		for _, entry := range result.Entries {
			id := entry.ID
			if _, err := tx.Exec(ctx, `delete from pgbase_meta.user_migrations where id=$1`, id); err != nil {
				return fmt.Errorf("delete retired user migration %s: %w", id, err)
			}
		}
		return nil
	})
	if err != nil {
		return HistoryCleanup{}, err
	}
	return result, nil
}

// HistorySync adopts one already-present generated schema migration only after
// proving that the database is at that migration's exact target snapshot.
func (r *Runner) HistorySync(ctx context.Context, id string) (Entry, error) {
	if r == nil || r.pool == nil {
		return Entry{}, errors.New("user migration pool is nil")
	}
	if r.snapshot == nil {
		return Entry{}, errors.New("user migration snapshot verification is unavailable")
	}
	index, exists := r.indexByID[id]
	if !exists {
		return Entry{}, fmt.Errorf("user migration %s is not compiled into this executable", id)
	}
	migration := r.migrations[index]
	if len(migration.BeforeSnapshot) == 0 || len(migration.AfterSnapshot) == 0 {
		return Entry{}, fmt.Errorf("user migration %s has no generated snapshot metadata", id)
	}
	var result Entry
	err := r.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := prepareMigration(ctx, tx); err != nil {
			return err
		}
		if _, err := lockSchemaVersion(ctx, tx); err != nil {
			return err
		}
		applied, err := r.applied(ctx, tx)
		if err != nil {
			return err
		}
		if stored, exists := applied[id]; exists {
			if !bytes.Equal(stored.revision, migration.Revision[:]) {
				return fmt.Errorf("user migration %s revision mismatch", id)
			}
			result = migration.entry(stored, true)
			return nil
		}
		if err := inspect(r.migrations, applied); err != nil {
			return err
		}
		if index != len(applied) {
			return fmt.Errorf("user migration %s is not the next pending source migration", id)
		}
		current, err := r.snapshot(ctx, tx)
		if err != nil {
			return fmt.Errorf("snapshot current database: %w", err)
		}
		equivalent, err := schema.MigrationSnapshotsEquivalent(current, migration.AfterSnapshot)
		if err != nil {
			return err
		}
		if !equivalent {
			return fmt.Errorf("user migration %s target snapshot does not match the database", id)
		}
		var appliedAt time.Time
		if err := tx.QueryRow(ctx, `insert into pgbase_meta.user_migrations(id,revision,applied_at,execution_ms) values($1,$2,transaction_timestamp(),0) returning applied_at`, id, migration.Revision[:]).Scan(&appliedAt); err != nil {
			return err
		}
		result = migration.entry(storedEntry{appliedAt: appliedAt}, true)
		return nil
	})
	return result, err
}

func (r *Runner) verifyControlState(ctx context.Context, tx pgx.Tx, before map[string]storedEntry, schemaVersion int64) error {
	after, err := r.applied(ctx, tx)
	if err != nil {
		return err
	}
	if len(after) != len(before) {
		return errors.New("user migration callback changed the managed migration ledger")
	}
	for id, expected := range before {
		actual, ok := after[id]
		if !ok || !bytes.Equal(actual.revision, expected.revision) ||
			!actual.appliedAt.Equal(expected.appliedAt) || actual.executionMS != expected.executionMS {
			return errors.New("user migration callback changed the managed migration ledger")
		}
	}
	var currentVersion int64
	if err := tx.QueryRow(ctx, `select version from pgbase_meta.schema_state where singleton`).Scan(&currentVersion); err != nil {
		return err
	}
	if currentVersion != schemaVersion {
		return errors.New("user migration callback changed the managed schema version")
	}
	return nil
}

type storedEntry struct {
	revision    []byte
	appliedAt   time.Time
	executionMS int64
}

func (r *Runner) applied(ctx context.Context, db database.DBTX) (map[string]storedEntry, error) {
	rows, err := db.Query(ctx, `select id,revision,applied_at,execution_ms from pgbase_meta.user_migrations order by id`)
	if err != nil {
		return nil, fmt.Errorf("read user migrations: %w", err)
	}
	defer rows.Close()
	result := map[string]storedEntry{}
	for rows.Next() {
		var id string
		var entry storedEntry
		if err := rows.Scan(&id, &entry.revision, &entry.appliedAt, &entry.executionMS); err != nil {
			return nil, err
		}
		result[id] = entry
	}
	return result, rows.Err()
}

func inspect(manifest []Migration, applied map[string]storedEntry) error {
	if len(applied) > len(manifest) {
		return errors.New("user migration history contains an unknown migration")
	}
	ids := slices.Sorted(maps.Keys(applied))
	for index, id := range ids {
		if manifest[index].ID != id {
			return fmt.Errorf("user migration history is not a manifest prefix at %q", id)
		}
		if !bytes.Equal(manifest[index].Revision[:], applied[id].revision) {
			return fmt.Errorf("user migration %s revision mismatch", id)
		}
	}
	return nil
}
