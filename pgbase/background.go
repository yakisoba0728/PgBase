package pgbase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/yakisoba0728/PgBase/internal/backup"
)

type backupStorageRecovery struct {
	controller *backup.StorageController
	logger     *slog.Logger
}

func (r backupStorageRecovery) Run(ctx context.Context) error {
	return sampleLoop(ctx, 30*time.Second, func(ctx context.Context) {
		pass, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := r.controller.RecoverPending(pass); err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "backup publication recovery deferred", "error", err)
		}
	})
}

type backgroundRunner interface {
	Run(context.Context) error
}

// sampleLoop samples immediately and then on the interval until the context is
// cancelled, which is the app's shutdown signal. Both samplers run this shape.
func sampleLoop(ctx context.Context, interval time.Duration, sample func(context.Context)) error {
	sample(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sample(ctx)
		}
	}
}

// closeGate closes a first-sample gate exactly once, from the one sampling
// goroutine. Only tests wait on it; a request served earlier sees no sample.
func closeGate(gate chan struct{}) {
	select {
	case <-gate:
	default:
		close(gate)
	}
}

type namedBackgroundRunner struct {
	name   string
	runner backgroundRunner
}

// A cancelled PostgreSQL write can surface as a transport timeout. Inspect
// the context as each runner exits, before stopping its siblings.
func (r namedBackgroundRunner) run(ctx context.Context) error {
	err := r.runner.Run(ctx)
	cancelled := ctx.Err()
	if err == nil {
		if cancelled == nil {
			return fmt.Errorf("%s stopped unexpectedly", r.name)
		}
		return nil
	}
	var timeout net.Error
	if cancelled != nil && (errors.Is(err, cancelled) || (errors.As(err, &timeout) && timeout.Timeout())) {
		return nil
	}
	return fmt.Errorf("%s: %w", r.name, err)
}

func (a *App) backgroundRunners() []namedBackgroundRunner {
	runners := make([]namedBackgroundRunner, 0, 15)
	if a.backupGate != nil && a.backupGate.Active() {
		runners = append(runners, namedBackgroundRunner{"PostgreSQL writer gate", a.backupGate})
	}
	if a.runtimeSettings != nil {
		runners = append(runners, namedBackgroundRunner{"runtime settings refresh", runtimeSettingsRefresher{a.runtimeSettings, a.options.Logger, a.backupSchedule}})
	}
	if a.options.Backups.controller != nil {
		runners = append(runners, namedBackgroundRunner{"backup publication recovery", backupStorageRecovery{a.options.Backups.controller, a.options.Logger}})
	}
	for _, candidate := range []namedBackgroundRunner{
		{"administrator authentication cleaner", a.cleaner},
		{"record idempotency cleaner", a.recordCleaner},
		{"record outbox delivery", a.realtimeWorker},
		{"scheduled jobs", a.jobWorker},
		{"file object maintenance", a.fileWorker},
		{"file storage migration", a.storageMigrationWorker},
		{"schema operation maintenance", a.schemaOperations},
		{"schema listener", a.schemaListener},
		{"record membership writer", a.membershipWriter},
		{"system status sampler", a.systemStatus},
		{"schema health sampler", a.schemaHealth},
		{"user migration source recovery", a.userMigrationSources},
	} {
		if candidate.runner != nil {
			runners = append(runners, candidate)
		}
	}

	return runners
}

// The first worker exit (or parent cancellation) signals the server to
// stop accepting requests. Only shutdown waits for every worker to return.
func (a *App) startBackground(ctx context.Context) <-chan struct{} {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.closeMu.Lock()
	a.backgroundCancel = cancel
	a.backgroundStopping = ctx.Done()
	a.backgroundDone = done
	a.closeMu.Unlock()

	runners := a.backgroundRunners()
	go func() {
		defer close(done)
		defer cancel()
		results := make(chan error, len(runners))
		for _, runner := range runners {
			go func() { results <- runner.run(ctx) }()
		}
		for i := range runners {
			if err := <-results; err != nil {
				// Publish the cause before waking Run, even if another worker
				// ignores cancellation and outlives the shutdown deadline.
				a.closeMu.Lock()
				a.backgroundErr = errors.Join(a.backgroundErr, err)
				a.closeMu.Unlock()
			}
			if i == 0 {
				cancel()
			}
		}
	}()
	return ctx.Done()
}
