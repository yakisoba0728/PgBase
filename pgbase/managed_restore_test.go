package pgbase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

func TestManagedRestoreDiscardsProvisionedTargetWhenOpeningFails(t *testing.T) {
	openErr := errors.New("open restored database")
	target := backup.Target{DatabaseURL: "postgres://restored", FilesDirectory: filepath.Join(t.TempDir(), "files")}
	var discarded backup.Target
	discardedCalls := 0
	host := &managedHost{
		options: Options{Backups: BackupOptions{Directory: t.TempDir()}, ShutdownTimeout: time.Second},
		restore: managedRestoreDependencies{
			restoreNew:   func(context.Context, string, string, string) (backup.Target, error) { return target, nil },
			openDatabase: func(context.Context, string, time.Duration, bool) (*database.Pool, error) { return nil, openErr },
			discard: func(_ context.Context, got backup.Target) error {
				discardedCalls++
				discarded = got
				return nil
			},
		},
	}

	err := host.restoreBackup(context.Background(), "backup")
	if !errors.Is(err, openErr) {
		t.Fatalf("restore error = %v, want opening error", err)
	}
	if discardedCalls != 1 || discarded != target {
		t.Fatalf("discard calls=%d target=%#v, want one discard of %#v", discardedCalls, discarded, target)
	}
}

func TestManagedActivationKeepsMetricsOnTheServingApp(t *testing.T) {
	current, next := &appTelemetryRecorder{}, &appTelemetryRecorder{}
	serving := &App{recorder: current}
	candidate := &App{recorder: next}
	host := &managedHost{
		app: serving, options: Options{Backups: BackupOptions{Directory: t.TempDir()}},
		controller: &backup.StorageController{},
	}
	target := RestoreTarget{DatabaseURL: "postgres://restored", FilesDirectory: t.TempDir()}
	options := host.options
	options.DatabaseURL = target.DatabaseURL
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := host.activateTarget(cancelled, target, nil, candidate, options); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled activation returned %v", err)
	}
	if host.app != serving || host.targetReferenced(target) {
		t.Fatal("cancelled activation replaced the serving app or persisted its receipt")
	}
	host.recordBackupResult(t.Context(), backup.Job{Operation: "restore", Status: "failed"})
	if _, err := host.activateTarget(t.Context(), target, nil, candidate, options); err != nil {
		t.Fatal(err)
	}
	if host.app != candidate || !host.targetReferenced(target) {
		t.Fatal("activation did not publish the candidate and its receipt")
	}
	host.recordBackupResult(t.Context(), backup.Job{Operation: "restore", Status: "completed"})
	for _, test := range []struct {
		recorder *appTelemetryRecorder
		outcome  observability.Outcome
	}{{current, observability.OutcomeFailure}, {next, observability.OutcomeSuccess}} {
		events := test.recorder.snapshot()
		if len(events) != 1 || events[0] != observability.OperationEvent(observability.OperationBackupRestore, test.outcome, 0) {
			t.Fatalf("events = %#v, want one %s restore", events, test.outcome)
		}
	}
}

func TestManagedShutdownRejectsLateRestoreActivation(t *testing.T) {
	host := &managedHost{options: Options{Backups: BackupOptions{Directory: t.TempDir()}}}
	if err := host.shutdown(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	target := RestoreTarget{DatabaseURL: "postgres://late", FilesDirectory: t.TempDir()}
	if _, err := host.activateTarget(t.Context(), target, nil, &App{}, host.options); !errors.Is(err, errAppClosed) {
		t.Fatalf("activation error = %v, want closed app", err)
	}
	if _, err := os.Stat(host.targetPath()); !os.IsNotExist(err) || host.app != nil {
		t.Fatal("a restore was published after shutdown")
	}
}
