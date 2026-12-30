package migrate

import (
	"context"
	"fmt"
	"time"

	"github.com/yakisoba0728/PgBase/internal/observability"
)

// HistoryState is the checksum-pinned migration history at one point in time.
type HistoryState struct {
	Version  int64
	Checksum [32]byte
	Dirty    bool
}

// UpThroughReceipt records the committed history observed before and after an
// exact-target migration attempt.
type UpThroughReceipt struct {
	Target int64
	Before HistoryState
	After  HistoryState
}

// UpThrough applies the latest embedded migration only when the committed
// history is clean and exactly one manifest entry behind the target.
func (r *Runner) UpThrough(ctx context.Context, target int64) (receipt UpThroughReceipt, err error) {
	started := time.Now()
	defer r.finishOperation(ctx, observability.OperationMigrationUp, started, &err)
	receipt.Target = target
	if err := r.validate(); err != nil {
		return receipt, err
	}
	if len(r.migrations) == 0 || r.migrations[len(r.migrations)-1].Version != target {
		return receipt, fmt.Errorf("system migration target %d is not the latest embedded version", target)
	}
	targetMigration := r.migrations[len(r.migrations)-1]
	exact := exactTarget{receipt: &receipt}
	if len(r.migrations) > 1 {
		exact.previousVersion = r.migrations[len(r.migrations)-2].Version
	}
	applied, _, err := readAppliedIfPresent(ctx, r.pool)
	if err != nil {
		return receipt, err
	}
	if err := exact.check(inspectHistory(r.migrations, applied)); err != nil {
		return receipt, err
	}
	if err := r.applyPending(ctx, &exact); err != nil {
		return receipt, err
	}

	applied, present, err := readAppliedIfPresent(ctx, r.pool)
	if err != nil {
		return receipt, fmt.Errorf("read back system migration history: %w", err)
	}
	inspection := inspectHistory(r.migrations, applied)
	receipt.After = inspection.state
	return receipt, verifyExactTargetReadback(inspection, present, target, targetMigration.SHA256)
}

// verifyExactTargetReadback rejects a committed history that does not match the
// approved target. A rollout job treats this error as a release blocker: the
// migration transaction reported success, so anything the freshly committed
// history disagrees about means the database is not the one the release was
// approved against.
func verifyExactTargetReadback(inspection historyInspection, present bool, target int64, want [32]byte) error {
	if !present {
		return fmt.Errorf("verify system migration target %d: committed history table is missing", target)
	}
	if err := inspection.cleanError(); err != nil {
		return fmt.Errorf("verify system migration target %d: %w", target, err)
	}
	if inspection.state.Version != target || inspection.state.Checksum != want {
		return fmt.Errorf("verify system migration target %d: committed history does not match target", target)
	}
	return nil
}

type exactTarget struct {
	receipt         *UpThroughReceipt
	previousVersion int64
}

// Check both the preflight snapshot and the authoritative locked snapshot.
// A concurrent updater may have reached the target between the two reads.
func (target exactTarget) check(inspection historyInspection) error {
	target.receipt.Before = inspection.state
	return exactTargetPrecondition(inspection, target.receipt.Target, target.previousVersion)
}

func exactTargetPrecondition(inspection historyInspection, target, previousVersion int64) error {
	if err := inspection.cleanError(); err != nil {
		return err
	}
	if inspection.state.Version != target && inspection.state.Version != previousVersion {
		return fmt.Errorf("system migration target %d requires current version %d or %d, got %d", target, target, previousVersion, inspection.state.Version)
	}
	return nil
}
