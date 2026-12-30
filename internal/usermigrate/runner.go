package usermigrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

const (
	userMigrationLock int64 = 0x7067626173650004
	schemaWriterLock  int64 = 0x7067626173650002
)

var validID = regexp.MustCompile(`^[0-9]{4,14}_[a-z0-9]+(?:_[a-z0-9]+)*$`)

type Runner struct {
	pool        *database.Pool
	migrations  []Migration
	indexByID   map[string]int
	validate    Validator
	afterCommit AfterCommit
	snapshot    func(context.Context, database.DBTX) ([]byte, error)
}

func New(pool *database.Pool, migrations []Migration, validate Validator, afterCommit AfterCommit) (*Runner, error) {
	return NewWithSnapshotReader(pool, migrations, validate, afterCommit, nil)
}

func NewWithSnapshotReader(pool *database.Pool, migrations []Migration, validate Validator, afterCommit AfterCommit, snapshot func(context.Context, database.DBTX) ([]byte, error)) (*Runner, error) {
	manifest := append([]Migration(nil), migrations...)
	for index := range manifest {
		manifest[index].BeforeSnapshot = append([]byte(nil), manifest[index].BeforeSnapshot...)
		manifest[index].AfterSnapshot = append([]byte(nil), manifest[index].AfterSnapshot...)
	}
	if err := validateManifest(manifest); err != nil {
		return nil, err
	}
	indexByID := make(map[string]int, len(manifest))
	for index, migration := range manifest {
		indexByID[migration.ID] = index
	}
	return &Runner{pool: pool, migrations: manifest, indexByID: indexByID, validate: validate, afterCommit: afterCommit, snapshot: snapshot}, nil
}

func (r *Runner) List(ctx context.Context) ([]Entry, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("user migration pool is nil")
	}
	applied, err := r.applied(ctx, r.pool)
	if err != nil {
		return nil, err
	}
	if err := inspect(r.migrations, applied); err != nil {
		return nil, err
	}
	entries := make([]Entry, len(r.migrations))
	for i, migration := range r.migrations {
		stored, ok := applied[migration.ID]
		entries[i] = migration.entry(stored, ok)
	}
	return entries, nil
}

func (r *Runner) Up(ctx context.Context) ([]Result, error) {
	return r.runSteps(ctx, true, -1)
}

func (r *Runner) Down(ctx context.Context) (Result, error) {
	result, found, err := r.applyOne(ctx, false)
	if err != nil {
		return result, err
	}
	if !found {
		return Result{}, errors.New("no applied user migration to revert")
	}
	return result, nil
}

// DownN reverts at most count migrations, newest first. A negative count
// reverts every applied migration. Zero performs no work. Each migration uses
// its own transaction, so a later failure does not undo successful rollbacks.
func (r *Runner) DownN(ctx context.Context, count int) ([]Result, error) {
	return r.runSteps(ctx, false, count)
}

// Each step commits independently. A refresh error is reported with the
// already committed step, while a transaction failure discards that step.
func (r *Runner) runSteps(ctx context.Context, up bool, count int) ([]Result, error) {
	results := []Result{}
	for count < 0 || len(results) < count {
		result, found, err := r.applyOne(ctx, up)
		if found {
			results = append(results, result)
		}
		if err != nil || !found {
			return results, err
		}
	}
	return results, nil
}

func (r *Runner) applyOne(ctx context.Context, up bool) (result Result, found bool, err error) {
	if r == nil || r.pool == nil {
		return result, false, errors.New("user migration pool is nil")
	}
	err = r.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := prepareMigration(ctx, tx); err != nil {
			return err
		}
		schemaVersion, err := lockSchemaVersion(ctx, tx)
		if err != nil {
			return fmt.Errorf("lock schema state: %w", err)
		}
		applied, err := r.applied(ctx, tx)
		if err != nil {
			return err
		}
		if err := inspect(r.migrations, applied); err != nil {
			return err
		}
		index := len(applied)
		if !up {
			index--
		}
		if index < 0 || index >= len(r.migrations) {
			return nil
		}
		result, err = r.runStep(ctx, tx, r.migrations[index], up, applied, schemaVersion)
		found = err == nil
		return err
	})
	if err != nil {
		return Result{}, false, err
	}
	if found && r.afterCommit != nil {
		if err := r.afterCommit(ctx); err != nil {
			return result, true, fmt.Errorf("refresh schema after user migration: %w", err)
		}
	}
	return result, found, nil
}

// runStep executes only inside a locked transaction. The application
// callback must leave both ledgers intact before its effects can be recorded.
func (r *Runner) runStep(ctx context.Context, tx pgx.Tx, migration Migration, up bool,
	applied map[string]storedEntry, schemaVersion int64,
) (Result, error) {
	callback := migration.Up
	direction := "up"
	if !up {
		callback, direction = migration.Down, "down"
	}
	started := time.Now()
	if err := callback(ctx, tx); err != nil {
		return Result{}, fmt.Errorf("user migration %s %s: %w", migration.ID, direction, err)
	}
	executionMS := time.Since(started).Milliseconds()
	if err := r.verifyControlState(ctx, tx, applied, schemaVersion); err != nil {
		return Result{}, fmt.Errorf("validate user migration %s control state: %w", migration.ID, err)
	}
	if r.validate != nil {
		if err := r.validate(ctx, tx); err != nil {
			return Result{}, fmt.Errorf("validate user migration %s: %w", migration.ID, err)
		}
	}

	var err error
	if up {
		_, err = tx.Exec(ctx, `insert into pgbase_meta.user_migrations(id,revision,applied_at,execution_ms) values($1,$2,transaction_timestamp(),$3)`, migration.ID, migration.Revision[:], executionMS)
	} else {
		_, err = tx.Exec(ctx, `delete from pgbase_meta.user_migrations where id=$1 and revision=$2`, migration.ID, migration.Revision[:])
	}
	if err != nil {
		return Result{}, fmt.Errorf("record user migration %s: %w", migration.ID, err)
	}
	if _, err := tx.Exec(ctx, `insert into pgbase_meta.user_migration_schema_versions(version,migration_id,direction,revision,applied_at) values($1,$2,$3,$4,transaction_timestamp())`, schemaVersion+1, migration.ID, direction, migration.Revision[:]); err != nil {
		return Result{}, fmt.Errorf("record user migration schema version %s: %w", migration.ID, err)
	}
	if _, err := tx.Exec(ctx, `update pgbase_meta.schema_state set version=version+1,updated_at=transaction_timestamp() where singleton`); err != nil {
		return Result{}, fmt.Errorf("advance schema state: %w", err)
	}

	entry := migration.entry(storedEntry{appliedAt: time.Now(), executionMS: executionMS}, up)
	return Result{Migration: entry, Direction: direction, Applied: up}, nil
}

// These locks serialize both maintenance and migration writers. Cleanup
// only needs the advisory locks and does not lock or advance schema_state.
func lockMigrationWriters(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1),pg_advisory_xact_lock($2)`, userMigrationLock, schemaWriterLock); err != nil {
		return fmt.Errorf("acquire user migration locks: %w", err)
	}
	return nil
}

func prepareMigration(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout='5s'; set local statement_timeout=0`); err != nil {
		return err
	}
	return lockMigrationWriters(ctx, tx)
}

func lockSchemaVersion(ctx context.Context, tx pgx.Tx) (int64, error) {
	var version int64
	err := tx.QueryRow(ctx, `select version from pgbase_meta.schema_state where singleton for update`).Scan(&version)
	return version, err
}

func validateManifest(migrations []Migration) error {
	for index, migration := range migrations {
		if !validID.MatchString(migration.ID) || migration.Revision == ([32]byte{}) || migration.Up == nil || migration.Down == nil {
			return fmt.Errorf("invalid user migration %q", migration.ID)
		}
		if index > 0 && migrations[index-1].ID >= migration.ID {
			return errors.New("user migrations must be unique and strictly ordered")
		}
	}
	return nil
}
