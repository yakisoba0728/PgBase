package pgbase

import (
	"context"
	"fmt"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/jobs"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

// newJobService converts public option handlers into the private durable
// runner. It registers every handler before scheduling anything, so a process
// never claims work it cannot execute.
func newJobService(ctx context.Context, pool *database.Pool, options Options, recorder observability.Recorder) (*jobs.Service, error) {
	// Managed backups own a built-in durable worker even when an embedder has
	// not enabled arbitrary application jobs. Without it a saved backup
	// schedule would be merely descriptive.
	if !options.JobsEnabled {
		if options.Backups.Directory == "" {
			return nil, nil
		}
		// Keep the backup worker independent of application job opt-in.
		options.Jobs = nil
	}
	registry := jobs.NewRegistry()
	for _, configured := range options.Jobs {
		if configured.Name == jobs.ManagedBackupName {
			return nil, fmt.Errorf("scheduled job %q is reserved for managed backups: %w", configured.Name, jobs.ErrNotManageable)
		}
		job := configured
		if err := registry.Register(job.Name, func(ctx context.Context, run jobs.Job) error {
			return job.Handler(ctx, JobRun{
				JobID:           run.ID,
				Name:            run.Name,
				FenceGeneration: run.FenceGeneration,
				ScheduledAt:     run.ScheduledAt,
			})
		}); err != nil {
			return nil, fmt.Errorf("register scheduled job %q: %w", job.Name, err)
		}
	}
	service := jobs.NewServiceWithOptions(pool, registry, options.Logger, jobs.Options{
		RunRetention:   options.Operations.JobRunRetention,
		RunMaximumRows: options.Operations.JobRunMaximumRows,
		CursorSecret:   options.TokenSecret,
		Recorder:       recorder,
	})
	for _, configured := range options.Jobs {
		timezone := configured.Timezone
		if timezone == "" {
			timezone = "UTC"
		}
		if err := service.EnsureScheduledInTimezone(ctx, configured.Name, configured.Schedule, timezone); err != nil {
			return nil, fmt.Errorf("schedule job %q: %w", configured.Name, err)
		}
	}
	return service, nil
}

func registerRuntimeJob(ctx context.Context, service *jobs.Service, configured ScheduledJob) error {
	// The managed backup has a separate worker installed at startup. The
	// ordinary worker never claims this name, even when backups are disabled.
	if configured.Name == jobs.ManagedBackupName {
		return fmt.Errorf("scheduled job %q is reserved for managed backups: %w", configured.Name, jobs.ErrNotManageable)
	}
	if configured.Handler == nil {
		return fmt.Errorf("register scheduled job %q: handler is required", configured.Name)
	}
	timezone := configured.Timezone
	if timezone == "" {
		timezone = "UTC"
	}
	return service.Register(ctx, configured.Name, configured.Schedule, timezone, true, func(ctx context.Context, run jobs.Job) error {
		return configured.Handler(ctx, JobRun{JobID: run.ID, Name: run.Name, FenceGeneration: run.FenceGeneration, ScheduledAt: run.ScheduledAt})
	})
}
