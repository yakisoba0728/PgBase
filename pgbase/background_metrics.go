package pgbase

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/realtime"
)

// optionalRecorder keeps a disabled metrics registry a nil interface, so
// services can test for "no recorder" without a typed-nil surprise.
func optionalRecorder(metrics *observability.Metrics) observability.Recorder {
	if metrics == nil {
		return nil
	}
	return metrics
}

// backupFinishRelay forwards finished backup jobs to the metrics of the
// application currently serving. RunManaged keeps one backup manager across
// the applications it replaces on restore, so the manager cannot hold any one
// application's registry.
type backupFinishRelay struct {
	recorder atomic.Pointer[observability.Recorder]
}

func (r *backupFinishRelay) set(recorder observability.Recorder) {
	if r == nil {
		return
	}
	if recorder == nil {
		r.recorder.Store(nil)
		return
	}
	r.recorder.Store(&recorder)
}

func (r *backupFinishRelay) finished(ctx context.Context, job backup.Job) {
	if r == nil {
		return
	}
	if recorder := r.recorder.Load(); recorder != nil {
		recordBackupJob(ctx, *recorder, job)
	}
}

// recordBackupJob reports a finished create or restore job with its outcome
// and the time from acceptance to its final receipt.
func recordBackupJob(ctx context.Context, recorder observability.Recorder, job backup.Job) {
	if recorder == nil {
		return
	}
	operation := observability.OperationBackupCreate
	if job.Operation == "restore" {
		operation = observability.OperationBackupRestore
	}
	outcome := observability.OutcomeSuccess
	if job.Status != "completed" {
		outcome = observability.OutcomeFailure
	}
	recorder.Record(ctx, observability.OperationEvent(operation, outcome, max(0, job.UpdatedAt.Sub(job.CreatedAt))))
}

// backgroundSampler reads the durable state of background work for the
// /metrics background gauges. Every query is answered from a partial or small
// index: pending and dead deliveries, enabled jobs, retained backup receipts.
func backgroundSampler(pool *database.Pool, realtimeService *realtime.Service) observability.BackgroundSampler {
	return func(ctx context.Context) (observability.BackgroundState, error) {
		var state observability.BackgroundState
		queue, err := realtimeService.QueueStatus(ctx)
		if err != nil {
			return state, err
		}
		state.RealtimePending, state.RealtimeDead, state.RealtimeOldestPending = queue.Pending, queue.Dead, queue.OldestPending
		var lastBackup *time.Time
		if err := pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM pgbase_meta.scheduled_jobs WHERE enabled AND last_error IS NOT NULL),
 (SELECT max(updated_at) FROM pgbase_meta.backup_storage_operations WHERE status='committed')`).Scan(&state.JobsFailing, &lastBackup); err != nil {
			return state, err
		}
		state.BackupLastSuccess = lastBackup
		return state, nil
	}
}
