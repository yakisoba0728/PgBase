//go:build integration

package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/testutil"
	"github.com/yakisoba0728/PgBase/migrations/system"
)

func (s *Service) claim(ctx context.Context) ([]claimedJob, error) {
	return s.claimNamed(ctx, s.registry.names())
}

func TestRunnerClaimsOnceFencesStaleWorkersAndRecoversFailures(t *testing.T) {
	ctx := context.Background()
	pool := jobsTestPool(t)
	insertJob(t, pool, "once", "@every 1h")

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	registry := NewRegistry()
	if err := registry.Register("once", func(context.Context, Job) error {
		calls.Add(1)
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first := NewService(pool, registry, nil)
	second := NewService(pool, registry, nil)
	done := make(chan error, 1)
	go func() { done <- first.RunOnce(ctx) }()
	<-started
	if err := second.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent claims invoked %d handlers, want 1", calls.Load())
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	insertJob(t, pool, "fenced", "@every 1h")
	if err := registry.Register("fenced", func(context.Context, Job) error { return nil }); err != nil {
		t.Fatal(err)
	}
	stale, err := first.claim(ctx)
	if err != nil || len(stale) != 1 {
		t.Fatalf("first claim = %#v, %v", stale, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pgbase_meta.scheduled_jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, stale[0].ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := second.claim(ctx)
	if err != nil || len(fresh) != 1 {
		t.Fatalf("reclaim = %#v, %v", fresh, err)
	}
	if stale[0].ScheduledAt.IsZero() || !fresh[0].ScheduledAt.Equal(stale[0].ScheduledAt) {
		t.Fatalf("retry scheduledAt changed: first=%s retry=%s", stale[0].ScheduledAt, fresh[0].ScheduledAt)
	}
	if err := first.renewBackupLease(ctx, stale[0]); err == nil {
		t.Fatal("expired owner renewed its lease")
	}
	if err := first.complete(ctx, stale[0], errors.New("stale failure")); err != nil {
		t.Fatal(err)
	}
	var token uuid.UUID
	var fence int64
	if err := pool.QueryRow(ctx, `SELECT lease_token,fence_generation FROM pgbase_meta.scheduled_jobs WHERE id=$1`, fresh[0].ID).Scan(&token, &fence); err != nil {
		t.Fatal(err)
	}
	if token != fresh[0].token || fence != fresh[0].FenceGeneration {
		t.Fatalf("stale completion replaced current lease token=%s fence=%d", token, fence)
	}

	insertJob(t, pool, "panic", "@every 1h")
	if err := registry.Register("panic", func(context.Context, Job) error { panic("contained") }); err != nil {
		t.Fatal(err)
	}
	if err := first.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var failure string
	if err := pool.QueryRow(ctx, `SELECT attempts,last_error FROM pgbase_meta.scheduled_jobs WHERE name='panic'`).Scan(&attempts, &failure); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || failure == "" {
		t.Fatalf("panic retry state attempts=%d failure=%q", attempts, failure)
	}
}

func TestManagedBackupRenewsLeaseAndRetriesAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := jobsTestPool(t)
	insertJob(t, pool, ManagedBackupName, "@every 1h")
	registry := NewRegistry()
	started := make(chan Job, 1)
	if err := registry.Register(ManagedBackupName, func(ctx context.Context, job Job) error {
		started <- job
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	regular := make(chan struct{}, 1)
	if err := registry.Register("regular", func(context.Context, Job) error {
		regular <- struct{}{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first := NewService(pool, registry, nil)
	first.backupHeartbeat = 20 * time.Millisecond
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- first.Run(stopping) }()
	var initial Job
	select {
	case initial = <-started:
	case <-ctx.Done():
		t.Fatal("managed backup did not start")
	}
	leaseUntil := func() time.Time {
		var value time.Time
		if err := pool.QueryRow(ctx, `SELECT lease_until FROM pgbase_meta.scheduled_jobs WHERE id=$1`, initial.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	firstLease := leaseUntil()
	insertJob(t, pool, "regular", "@every 1h")
	select {
	case <-regular:
	case <-ctx.Done():
		t.Fatal("backup held up the ordinary scheduler")
	}
	// The ordinary job can finish before the first 20 ms heartbeat fires; wait for a renewal.
	for renewed := leaseUntil(); !renewed.After(firstLease); renewed = leaseUntil() {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatalf("backup lease not refreshed: first=%s current=%s", firstLease, renewed)
		}
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("scheduler shutdown = %v", err)
	}
	var attempts int
	var failed, released bool
	if err := pool.QueryRow(ctx, `SELECT attempts,last_error IS NOT NULL,lease_token IS NULL
 FROM pgbase_meta.scheduled_jobs WHERE id=$1`, initial.ID).Scan(&attempts, &failed, &released); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !failed || !released {
		t.Fatalf("interrupted occurrence attempts=%d failed=%t released=%t", attempts, failed, released)
	}
	if _, err := pool.Exec(ctx, `UPDATE pgbase_meta.scheduled_jobs SET next_run_at=clock_timestamp() WHERE id=$1`, initial.ID); err != nil {
		t.Fatal(err)
	}
	second := NewService(pool, NewRegistry(), nil)
	var retried Job
	if err := second.registry.Register(ManagedBackupName, func(_ context.Context, job Job) error {
		retried = job
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := second.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if retried.ID != initial.ID || !retried.ScheduledAt.Equal(initial.ScheduledAt) || retried.FenceGeneration <= initial.FenceGeneration {
		t.Fatalf("retry replaced its occurrence: failed=%+v retried=%+v", initial, retried)
	}
}

func TestRunnerTimeoutAndShutdown(t *testing.T) {
	ctx := context.Background()
	pool := jobsTestPool(t)
	insertJob(t, pool, "timeout", "@every 1h")
	registry := NewRegistry()
	canceled := make(chan struct{})
	if err := registry.Register("timeout", func(ctx context.Context, _ Job) error {
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	runner := NewService(pool, registry, nil)
	runner.timeout = 20 * time.Millisecond // execution stays below the fixed one-minute lease.
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("handler did not receive its execution timeout")
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runner.Run(stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run shutdown error = %v", err)
	}
}

func TestIgnoringHandlerMayRunTwiceButStaleCompletionIsFenced(t *testing.T) {
	ctx := context.Background()
	pool := jobsTestPool(t)
	insertJob(t, pool, "ignores-cancellation", "@every 1h")
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	registry := NewRegistry()
	if err := registry.Register("ignores-cancellation", func(context.Context, Job) error {
		if calls.Add(1) == 1 {
			close(started)
			<-release // Deliberately ignores the runner deadline.
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first, second := NewService(pool, registry, nil), NewService(pool, registry, nil)
	first.timeout = 10 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- first.RunOnce(ctx) }()
	<-started
	if _, err := pool.Exec(ctx, `update pgbase_meta.scheduled_jobs set lease_until=clock_timestamp()-interval '1 second' where name='ignores-cancellation'`); err != nil {
		t.Fatal(err)
	}
	if err := second.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want duplicated at-least-once execution", calls.Load())
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var attempts int
	if err := pool.QueryRow(ctx, `select attempts from pgbase_meta.scheduled_jobs where name='ignores-cancellation'`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("stale completion modified current fenced metadata attempts=%d", attempts)
	}
}

func jobsTestPool(t *testing.T) *database.Pool {
	t.Helper()
	databaseURL := testutil.NewDatabase(t)
	migrations := system.Migrations()
	if len(migrations) < 15 || migrations[14].Name != "scheduled_jobs" {
		t.Fatal("scheduled jobs migration 15 must be embedded")
	}
	testutil.ApplySystemMigrationPrefix(t, databaseURL, migrations)
	pool, err := database.Open(context.Background(), databaseURL, 5*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func insertJob(t *testing.T, pool *database.Pool, name, schedule string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO pgbase_meta.scheduled_jobs(id,name,schedule,next_run_at)
 VALUES($1,$2,$3,clock_timestamp()-interval '1 second')`, uuid.New(), name, schedule); err != nil {
		t.Fatal(err)
	}
}

// A graceful stop usually ends the handler through its context. Its
// completion must still release the lease and record the failed run with
// backoff instead of leaving the job leased until expiry.
func TestShutdownCompletesTheInterruptedOrdinaryJob(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := jobsTestPool(t)
	insertJob(t, pool, "interrupted", "@every 1h")
	registry := NewRegistry()
	started := make(chan struct{})
	if err := registry.Register("interrupted", func(ctx context.Context, _ Job) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	runner := NewService(pool, registry, nil)
	stopping, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- runner.Run(stopping) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("handler did not start")
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run shutdown error = %v", err)
	}
	var released, failed, backedOff bool
	var status string
	if err := pool.QueryRow(ctx, `SELECT j.lease_token IS NULL AND j.lease_until IS NULL,j.last_error IS NOT NULL,j.next_run_at>clock_timestamp(),r.status
 FROM pgbase_meta.scheduled_jobs j JOIN pgbase_meta.scheduled_job_runs r ON r.job_id=j.id WHERE j.name='interrupted'`).Scan(&released, &failed, &backedOff, &status); err != nil {
		t.Fatal(err)
	}
	if !released || !failed || !backedOff || status != "failed" {
		t.Fatalf("interrupted job released=%t failed=%t backedOff=%t run=%s", released, failed, backedOff, status)
	}
}

// PostgreSQL text rejects NUL and invalid UTF-8. A handler error carrying
// such bytes must still be recorded and must release the lease.
func TestHandlerErrorWithUnstorableBytesIsRecorded(t *testing.T) {
	ctx := t.Context()
	pool := jobsTestPool(t)
	insertJob(t, pool, "raw-error", "@every 1h")
	registry := NewRegistry()
	if err := registry.Register("raw-error", func(context.Context, Job) error {
		return errors.New("upstream: bad\x00bytes\xff")
	}); err != nil {
		t.Fatal(err)
	}
	if err := NewService(pool, registry, nil).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var released bool
	var lastError, runError, status string
	if err := pool.QueryRow(ctx, `SELECT j.lease_token IS NULL,j.last_error,r.error,r.status
 FROM pgbase_meta.scheduled_jobs j JOIN pgbase_meta.scheduled_job_runs r ON r.job_id=j.id WHERE j.name='raw-error'`).Scan(&released, &lastError, &runError, &status); err != nil {
		t.Fatal(err)
	}
	if !released || status != "failed" || lastError != "upstream: badbytes�" || runError != lastError {
		t.Fatalf("released=%t status=%s last_error=%q run error=%q", released, status, lastError, runError)
	}
}

// Due jobs run back to back rather than one per one-second tick.
func TestRunnerDrainsDueJobsWithoutWaitingForTicks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := jobsTestPool(t)
	registry := NewRegistry()
	const count = 5
	ran := make(chan struct{}, count)
	for index := range count {
		name := fmt.Sprintf("due-%d", index)
		insertJob(t, pool, name, "@every 1h")
		if err := registry.Register(name, func(context.Context, Job) error {
			ran <- struct{}{}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- NewService(pool, registry, nil).Run(stopping) }()
	for range count {
		select {
		case <-ran:
		case <-ctx.Done():
			t.Fatal("due jobs did not run")
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("%d due jobs took %s; they waited for ticks", count, elapsed)
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run shutdown error = %v", err)
	}
}
