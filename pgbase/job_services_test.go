package pgbase

import (
	"context"
	"errors"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/jobs"
)

func TestApplicationJobsCannotRegisterManagedBackupName(t *testing.T) {
	job := ScheduledJob{
		Name:     jobs.ManagedBackupName,
		Schedule: "@every 1h",
		Handler:  func(context.Context, JobRun) error { return nil },
	}
	// Both public registration paths reject the reserved name before writing
	// a durable row, including on a server without a backup manager.
	ordinary := job
	ordinary.Name = "ordinary"
	if _, err := newJobService(t.Context(), nil, Options{JobsEnabled: true, Jobs: []ScheduledJob{ordinary, job}}, nil); !errors.Is(err, jobs.ErrNotManageable) {
		t.Fatalf("startup registration = %v", err)
	}
	registry := jobs.NewRegistry()
	app := &App{options: Options{JobsEnabled: true}, jobWorker: jobs.NewService(nil, registry, nil)}
	if err := app.RegisterJob(t.Context(), job); !errors.Is(err, jobs.ErrNotManageable) {
		t.Fatalf("runtime registration = %v", err)
	}
	if err := registry.Register(job.Name, func(context.Context, jobs.Job) error { return nil }); err != nil {
		t.Fatalf("reserved name left occupied: %v", err)
	}
}

func TestBackupWorkerDoesNotEnableApplicationJobs(t *testing.T) {
	job := ScheduledJob{Name: "ordinary", Schedule: "@every 1h", Handler: func(context.Context, JobRun) error { return nil }}
	options := Options{Backups: BackupOptions{Directory: t.TempDir()}, Jobs: []ScheduledJob{job}}
	// A nil pool proves that no application schedule is persisted.
	service, err := newJobService(t.Context(), nil, options, nil)
	if err != nil || service == nil {
		t.Fatalf("backup-only service = %v, %v", service, err)
	}
	app := &App{options: options, jobWorker: service}
	if err := app.RegisterJob(t.Context(), job); err == nil {
		t.Fatal("backup-only process accepted an application job")
	}
	if err := app.RemoveJob(t.Context(), job.Name); err == nil {
		t.Fatal("backup-only process removed an application job")
	}
}
