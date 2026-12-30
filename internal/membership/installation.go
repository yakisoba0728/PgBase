package membership

import (
	"bytes"
	"context"
	"fmt"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/migrations/system"
)

type installationState uint8

const (
	installationInvalid installationState = iota
	installationPreMigration
	installationComplete
)

// Both writer fences and cursor traversal read these columns immediately
// after their operation-specific fields. Keep the scan order and acceptance
// rules together so they agree about partial installations and history drift.
type installationEvidence struct {
	capability, counters, ordinals, backfills, leases bool
	historyCount                                      int64
	historyMatches                                    bool
}

func (e *installationEvidence) tableTargets(prefix []any) []any {
	return append(prefix, &e.capability, &e.counters, &e.ordinals, &e.backfills, &e.leases)
}

func (e *installationEvidence) scanTargets(prefix []any) []any {
	return append(e.tableTargets(prefix), &e.historyCount, &e.historyMatches)
}

func (e installationEvidence) state() installationState {
	switch {
	case e.capability && e.counters && e.ordinals && e.backfills && e.leases:
		return installationComplete
	case !e.capability && !e.counters && !e.ordinals && !e.backfills && !e.leases:
		return installationPreMigration
	default:
		return installationInvalid
	}
}

func (e installationEvidence) complete(known int) bool {
	return e.state() == installationComplete && e.historyMatches &&
		e.historyCount >= 7 && e.historyCount <= int64(known)
}

func inspectInstallation(ctx context.Context, db database.DBTX) (installationState, error) {
	if db == nil {
		return installationInvalid, ErrUnavailable
	}
	var evidence installationEvidence
	if err := db.QueryRow(ctx, `select
		to_regclass('pgbase_meta.record_membership_capability') is not null,
		to_regclass('pgbase_meta.collection_creation_counters') is not null,
		to_regclass('pgbase_meta.record_creation_ordinals') is not null,
		to_regclass('pgbase_meta.record_membership_backfills') is not null,
		to_regclass('pgbase_meta.runtime_writer_leases') is not null`).Scan(evidence.tableTargets(nil)...); err != nil {
		return installationInvalid, fmt.Errorf("inspect record membership schema: %w", err)
	}
	state := evidence.state()
	if state == installationInvalid {
		return installationInvalid, ErrInvalidState
	}
	migrations := system.Migrations()
	expected := len(migrations)
	if state == installationPreMigration {
		expected = 6
	}
	if err := verifyExactMembershipHistory(ctx, db, migrations, expected); err != nil {
		return installationInvalid, err
	}
	return state, nil
}

func requireCompleteInstallation(ctx context.Context, db database.DBTX) error {
	installation, err := inspectInstallation(ctx, db)
	if err != nil {
		return err
	}
	if installation != installationComplete {
		return ErrInvalidState
	}
	return nil
}

func verifyExactMembershipHistory(ctx context.Context, db database.DBTX, migrations []system.Migration, expected int) error {
	rows, err := db.Query(ctx, `select version, checksum
		from pgbase_meta.system_migrations order by version limit $1`, len(migrations)+1)
	if err != nil {
		return fmt.Errorf("read pre-membership migration history: %w", err)
	}
	defer rows.Close()
	applied := make([]membershipMigrationHistory, 0, len(migrations)+1)
	for rows.Next() {
		var migration membershipMigrationHistory
		if err := rows.Scan(&migration.version, &migration.checksum); err != nil {
			return fmt.Errorf("scan pre-membership migration history: %w", err)
		}
		applied = append(applied, migration)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate pre-membership migration history: %w", err)
	}
	return validateMembershipHistoryPrefix(applied, migrations, expected)
}

type membershipMigrationHistory struct {
	version  int64
	checksum []byte
}

func containsMembershipMigration(migrations []system.Migration) bool {
	return len(migrations) >= 7 && migrations[5].Version == 6 && migrations[6].Version == 7
}

func validateMembershipHistoryPrefix(
	applied []membershipMigrationHistory,
	migrations []system.Migration,
	expected int,
) error {
	if !containsMembershipMigration(migrations) {
		return ErrInvalidState
	}
	switch {
	case expected == 6 && len(migrations) == 7:
		if len(applied) != 6 {
			return ErrInvalidState
		}
	case expected == len(migrations):
		if len(applied) < 7 || len(applied) > len(migrations) {
			return ErrInvalidState
		}
	default:
		return ErrInvalidState
	}
	for index, migration := range applied {
		if migration.version != migrations[index].Version ||
			!bytes.Equal(migration.checksum, migrations[index].SHA256[:]) {
			return ErrInvalidState
		}
	}
	return nil
}
