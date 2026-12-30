package observability

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/database"
)

const (
	// defaultRequestLogPruneRows bounds one cleanup statement per policy: at
	// most this many expired rows and this many rows over the cap. A backlog
	// left by a lowered retention or by failed cleanups is then removed over
	// several batches instead of by one delete that outlives every budget
	// and never commits.
	defaultRequestLogPruneRows = 5000
	// requestLogPruneWarningInterval spaces the repeated warning while cleanup
	// keeps failing.
	requestLogPruneWarningInterval = 5 * time.Minute
)

// PruneExpired applies the configured age limit without enforcing the row cap.
// It deletes in bounded statements until no expired row is left or ctx ends,
// so a deadline still keeps the rows removed before it.
func (l *RequestLog) PruneExpired(ctx context.Context) error {
	if l == nil || l.pool == nil {
		return nil
	}
	started := time.Now()
	var total int64
	for {
		deleted, err := l.prune(ctx, l.pool, 0)
		total += deleted
		if err != nil || deleted < int64(l.options.pruneRows) {
			l.observePrune(ctx, started, total, err)
			return err
		}
	}
}

// prune deletes at most pruneRows expired rows and pruneRows rows over
// maximumRows, oldest first, and reports how many it deleted.
func (l *RequestLog) prune(ctx context.Context, db requestLogExecutor, maximumRows int) (int64, error) {
	retention, revision := l.options.Retention, int64(0)
	if source := l.options.RuntimeRetention; source != nil {
		retention, revision = source()
		if retention < 24*time.Hour || revision < 1 {
			return 0, errors.New("invalid runtime request log retention")
		}
	}
	// Lock the matching settings row through the delete. A concurrent settings
	// update either follows this cleanup or makes its age policy stale. Both
	// candidate sets are read in index order (occurred_at, then id) and stop at
	// the limit, so an empty set costs one index probe and a backlog costs at
	// most the limit.
	result, err := db.Exec(ctx, `WITH current_policy AS MATERIALIZED (
		SELECT revision FROM pgbase_meta.runtime_settings WHERE singleton AND revision=$3 FOR SHARE
	), expired AS (
		SELECT id FROM pgbase_meta.request_logs
		WHERE occurred_at < statement_timestamp()-make_interval(secs=>$1)
			AND ($3=0 OR EXISTS (SELECT 1 FROM current_policy))
		ORDER BY occurred_at LIMIT $4
	), excess AS (
		SELECT id FROM pgbase_meta.request_logs
		WHERE $2::bigint>0 AND id <= GREATEST(0,(SELECT max(id) FROM pgbase_meta.request_logs)-$2)
		ORDER BY id LIMIT $4
	)
	DELETE FROM pgbase_meta.request_logs
	WHERE id IN (SELECT id FROM expired UNION ALL SELECT id FROM excess)`,
		int64(retention.Seconds()), maximumRows, revision, l.options.pruneRows)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected(), nil
}

// observePrune records one cleanup. While cleanups keep failing the table only
// grows, so the first failure warns at once and later ones at most every
// requestLogPruneWarningInterval; the first success after them says so.
func (l *RequestLog) observePrune(ctx context.Context, started time.Time, deleted int64, err error) {
	outcome := requestLogPruneOutcome(err)
	if l.options.Recorder != nil {
		l.options.Recorder.Record(ctx, OperationEvent(OperationRequestLogPrune, outcome, time.Since(started)))
	}
	l.pruneMu.Lock()
	defer l.pruneMu.Unlock()
	if err == nil {
		if l.pruneFailures > 0 {
			l.options.Logger.InfoContext(ctx, "request log cleanup recovered",
				"failed_attempts", l.pruneFailures, "deleted", deleted)
		}
		l.pruneFailures, l.pruneWarnedAt = 0, time.Time{}
		return
	}
	l.pruneFailures++
	now := time.Now()
	if l.pruneFailures > 1 && now.Sub(l.pruneWarnedAt) < requestLogPruneWarningInterval {
		return
	}
	l.pruneWarnedAt = now
	l.options.Logger.WarnContext(ctx, "request log cleanup failed; the table grows past its retention until a cleanup succeeds",
		"outcome", string(outcome), "consecutive_failures", l.pruneFailures, "deleted", deleted, "error", err)
}

func requestLogPruneOutcome(err error) Outcome {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return OutcomeSuccess
	case errors.Is(err, context.Canceled):
		return OutcomeCanceled
	// 57014 is a statement timeout (or cancel), 55P03 a lock timeout.
	case errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03"):
		return OutcomeBudget
	default:
		return OutcomeFailure
	}
}

func (l *RequestLog) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	if l == nil || l.pool == nil || before.IsZero() {
		return 0, errors.New("request log deletion is unavailable")
	}
	if err := l.Flush(ctx); err != nil {
		return 0, err
	}
	result, err := l.pool.Exec(ctx, `DELETE FROM pgbase_meta.request_logs WHERE occurred_at < $1`, before.UTC())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected(), nil
}

// requestLogPruneBudget leaves half of the remaining batch deadline for the
// rollback to the savepoint and the commit. Without a deadline nothing can
// close the connection underneath the batch, so the cleanup gets a fixed bound.
func requestLogPruneBudget(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 5 * time.Second
	}
	budget := time.Until(deadline) / 2
	if budget < time.Millisecond {
		return 0
	}
	return budget
}

// Keep cleanup failures inside a savepoint. The server must end a slow
// cleanup before the client deadline so the connection can still commit
// the inserted batch.
func (l *RequestLog) pruneAfterInsert(ctx context.Context, tx pgx.Tx) (int64, error) {
	budget := requestLogPruneBudget(ctx)
	if budget <= 0 {
		return 0, context.DeadlineExceeded
	}
	var deleted int64
	err := database.InSavepoint(ctx, tx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = %d", budget.Milliseconds())); err != nil {
			return err
		}
		var err error
		deleted, err = l.prune(ctx, tx, l.options.MaximumRows)
		return err
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}
