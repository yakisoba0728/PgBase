package migrate

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/migrations/system"
)

type appliedMigration struct {
	version     int64
	name        string
	executionMS int64
}

// Both update modes apply a clean manifest prefix's pending suffix in one
// transaction. The exact target additionally restricts that suffix to zero
// or one entry. Emit success logs only after the transaction commits.
func (r *Runner) applyPending(ctx context.Context, exact *exactTarget) error {
	var completed []appliedMigration
	err := r.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockMigrationTransaction(ctx, tx); err != nil {
			return err
		}
		applied, err := readLockedHistory(ctx, tx, exact != nil)
		if err != nil {
			return err
		}
		history := inspectHistory(r.migrations, applied)
		if exact != nil {
			if err := exact.check(history); err != nil {
				return err
			}
		} else if err := history.cleanError(); err != nil {
			return err
		}

		for _, migration := range r.migrations[len(applied):] {
			executionMS, err := applyMigration(ctx, tx, migration)
			if err != nil {
				return err
			}
			completed = append(completed, appliedMigration{version: migration.Version, name: migration.Name, executionMS: executionMS})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, migration := range completed {
		r.logger.Info("applied system migration", "version", migration.version, "name", migration.name, "execution_ms", migration.executionMS)
	}
	return nil
}

// A normal upgrade always runs the bootstrap SQL. An exact-target operation
// first rechecks the ledger under the advisory lock, avoiding DDL when present.
func readLockedHistory(ctx context.Context, tx pgx.Tx, exact bool) (map[int64][]byte, error) {
	if exact {
		applied, present, err := readAppliedIfPresent(ctx, tx)
		if err != nil || present {
			return applied, err
		}
	}
	if _, err := tx.Exec(ctx, bootstrapSQL); err != nil {
		return nil, fmt.Errorf("bootstrap system migration history: %w", err)
	}
	return readApplied(ctx, tx)
}

func lockMigrationTransaction(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "set local lock_timeout = '5s'"); err != nil {
		return fmt.Errorf("set migration lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
		return fmt.Errorf("disable request statement timeout for migrations: %w", err)
	}
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", advisoryLockKey); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	return nil
}

func applyMigration(ctx context.Context, tx pgx.Tx, migration system.Migration) (int64, error) {
	started := time.Now()
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		return 0, fmt.Errorf("apply system migration %d (%s): %w", migration.Version, migration.Name, err)
	}
	executionMS := time.Since(started).Milliseconds()
	if _, err := tx.Exec(ctx, `
		insert into pgbase_meta.system_migrations (version, name, checksum, execution_ms)
		values ($1, $2, $3, $4)`, migration.Version, migration.Name, migration.SHA256[:], executionMS); err != nil {
		return 0, fmt.Errorf("record system migration %d (%s): %w", migration.Version, migration.Name, err)
	}
	return executionMS, nil
}
