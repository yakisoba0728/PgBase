// Package jobs runs named, durable interval jobs. A migration stores only a
// handler name and schedule; application code registers the handler itself.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yakisoba0728/PgBase/internal/cursor"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

var ErrInvalidSchedule = errors.New("invalid job schedule")
var ErrDuplicateHandler = errors.New("duplicate job handler")

const (
	// A pass runs handlers sequentially. Claiming one at a time preserves the
	// 30-second execution deadline below the one-minute lease.
	claimBatch           = 1
	leaseDuration        = time.Minute
	jobTimeout           = 30 * time.Second
	backupTimeout        = 30 * time.Minute
	backupLeaseHeartbeat = 15 * time.Second
)

type Service struct {
	pool            *database.Pool
	registry        *Registry
	logger          *slog.Logger
	timeout         time.Duration
	backupHeartbeat time.Duration
	history         Options
	cursors         *cursor.Codec
}

func NewService(pool *database.Pool, registry *Registry, logger *slog.Logger) *Service {
	return NewServiceWithOptions(pool, registry, logger, Options{})
}

func NewServiceWithOptions(pool *database.Pool, registry *Registry, logger *slog.Logger, options Options) *Service {
	if registry == nil {
		registry = NewRegistry()
	}
	if logger == nil {
		logger = slog.Default()
	}
	options = options.normalized()
	return &Service{pool: pool, registry: registry, logger: logger, timeout: jobTimeout, backupHeartbeat: backupLeaseHeartbeat, history: options, cursors: cursor.NewCodec(options.CursorSecret)}
}

// Run polls with a bounded cadence. Claims survive restarts because stale
// leases are eligible again, and execution never occurs inside the claim tx.
// Handlers receive a deadline but are extension code: a handler that ignores
// cancellation may run again after lease expiry. FenceGeneration protects job
// metadata updates; handlers with external side effects must be idempotent or
// apply their own generation fence.
func (s *Service) Run(ctx context.Context) error {
	if _, ok := s.registry.handler(ManagedBackupName); ok {
		backupCtx, stopBackup := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = s.run(backupCtx, func() []string { return []string{ManagedBackupName} })
		}()
		defer func() {
			stopBackup()
			<-done
		}()
	}
	return s.run(ctx, s.operatorJobNames)
}

func (s *Service) run(ctx context.Context, names func() []string) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		claimed, err := s.runOnce(ctx, names())
		if err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "scheduled job pass deferred")
		}
		// A pass that ran a job looks again at once, so due jobs run back to
		// back instead of one per tick. An idle or failed pass waits.
		if err == nil && claimed > 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Service) RunOnce(ctx context.Context) error {
	_, err := s.runOnce(ctx, s.registry.names())
	return err
}

// runOnce reports how many jobs it claimed. Every claim is completed even if
// another one's completion fails, so one bad claim cannot strand the others'
// leases.
func (s *Service) runOnce(ctx context.Context, names []string) (int, error) {
	claims, err := s.claimNamed(ctx, names)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, claim := range claims {
		runErr := s.executeClaim(ctx, claim)
		errs = append(errs, s.completeDetached(ctx, claim, runErr))
	}
	return len(claims), errors.Join(errs...)
}

// executeClaim owns the handler deadline and reports exactly one operation
// for a registered handler. Persisting the result has a separate shutdown
// budget so stopping the worker cannot strand a completed claim.
func (s *Service) executeClaim(ctx context.Context, claim claimedJob) error {
	handler, ok := s.registry.handler(claim.Name)
	if !ok {
		return fmt.Errorf("no handler registered for %q", claim.Name)
	}
	timeout := s.timeout
	if claim.Name == ManagedBackupName {
		timeout = backupTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	started := time.Now()
	var runErr error
	if claim.Name == ManagedBackupName {
		runErr = invokeWithHeartbeat(runCtx, handler, claim.Job, s.backupHeartbeat, func(renewCtx context.Context) error {
			return s.renewBackupLease(renewCtx, claim)
		})
	} else {
		runErr = invoke(runCtx, handler, claim.Job)
	}
	cancel()
	s.recordRun(ctx, runErr, time.Since(started))
	return runErr
}

// completeDetached records the outcome even when ctx was cancelled by a
// graceful stop, which is usually what ended the handler: the lease is then
// released and the retry backoff applied instead of the job staying leased
// until expiry and being claimed again without backoff.
func (s *Service) completeDetached(ctx context.Context, claim claimedJob, runErr error) error {
	completeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.complete(completeCtx, claim, runErr)
}

// recordRun reports one handler run. A run cut short by shutdown is canceled,
// not failed; a handler deadline is a failure.
func (s *Service) recordRun(ctx context.Context, err error, duration time.Duration) {
	if s.history.Recorder == nil {
		return
	}
	outcome := observability.OutcomeSuccess
	if err != nil {
		outcome = observability.OutcomeFailure
		if ctx.Err() != nil {
			outcome = observability.OutcomeCanceled
		}
	}
	s.history.Recorder.Record(ctx, observability.OperationEvent(observability.OperationJobRun, outcome, duration))
}

// A managed backup can outlive its initial lease. A failed renewal cancels
// the handler with the lease error, while an ordinary stop of the heartbeat
// must not turn a completed run into a cancellation.
func invokeWithHeartbeat(ctx context.Context, handler Handler, job Job, interval time.Duration, renew func(context.Context) error) error {
	runCtx, loseClaim := context.WithCancelCause(ctx)
	defer loseClaim(nil)
	heartbeatCtx, stopHeartbeat := context.WithCancel(runCtx)
	defer stopHeartbeat()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := renewWhileRunning(heartbeatCtx, interval, renew); err != nil {
			loseClaim(err)
		}
	}()
	err := invoke(runCtx, handler, job)
	stopHeartbeat()
	<-stopped
	// A final renewal can lose the lease while the handler is returning.
	if cause := context.Cause(runCtx); cause != nil && !errors.Is(err, cause) {
		return errors.Join(err, cause)
	}
	return err
}

func renewWhileRunning(ctx context.Context, interval time.Duration, renew func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		renewCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := renew(renewCtx)
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func invoke(ctx context.Context, handler Handler, job Job) (err error) {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("job handler panic: %v", recovered)
		}
	}()
	if err := handler(ctx, job); err != nil {
		return err
	}
	// A handler may stop on ctx.Done without returning an error. Keep the
	// interrupted occurrence eligible for retry instead of advancing it.
	return context.Cause(ctx)
}
