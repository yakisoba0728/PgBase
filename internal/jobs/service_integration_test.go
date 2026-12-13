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
	pool := jobsTestPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	insertJob(t, pool, "once", "@every 1h")

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	registry := NewRegistry()
	if err := registry.Register("once", func(ctx context.Context, _ Job) error {
		calls.Add(1)
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatal(err)
	}
	first := NewService(pool, registry, nil)
	second := NewService(pool, registry, nil)
	done := make(chan error, 1)
	go func() { done <- first.RunOnce(ctx) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first pass ended before handler entry: %v", err)
	case <-ctx.Done():
		t.Fatal("first handler did not start")
	}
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

func TestLeaseExpiryWhileWaitingForJobLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := jobsTestPool(t)
	s := NewService(pool, nil, nil)
	for _, operation := range []string{"renew", "success", "failure"} {
		t.Run(operation, func(t *testing.T) {
			insertJob(t, pool, operation, "@every 1h")
			claims, err := s.claimNamed(ctx, []string{operation})
			if err != nil || len(claims) != 1 {
				t.Fatalf("claim = %v, %v", claims, err)
			}
			claim := claims[0]
			if _, err := pool.Exec(ctx, `UPDATE pgbase_meta.scheduled_jobs
 SET lease_until=clock_timestamp()+interval '300 milliseconds' WHERE id=$1`, claim.ID); err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			// Hold a row lock without changing its version. PostgreSQL otherwise
			// rechecks UPDATE conditions on the new row and masks the race.
			if _, err := tx.Exec(ctx, `SELECT 1 FROM pgbase_meta.scheduled_jobs WHERE id=$1 FOR UPDATE`, claim.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				switch operation {
				case "renew":
					done <- s.renewBackupLease(ctx, claim)
				case "success":
					done <- s.complete(ctx, claim, nil)
				case "failure":
					done <- s.complete(ctx, claim, errors.New("failure"))
				}
			}()
			if _, err := tx.Exec(ctx, `SELECT pg_sleep(greatest(0,extract(epoch FROM lease_until-clock_timestamp())))
 FROM pgbase_meta.scheduled_jobs WHERE id=$1`, claim.ID); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; (err != nil) != (operation == "renew") {
				t.Fatalf("%s after expiry = %v", operation, err)
			}
			var stillExpired bool
			if err := pool.QueryRow(ctx, `SELECT lease_token=$2 AND lease_until<=clock_timestamp()
 FROM pgbase_meta.scheduled_jobs WHERE id=$1`, claim.ID, claim.token).Scan(&stillExpired); err != nil || !stillExpired {
				t.Fatalf("%s changed the expired lease: %v", operation, err)
			}
			if operation != "renew" && runStatuses(t, s, claim.ID) != RunSuperseded {
				t.Fatal("stale completion was not marked superseded")
			}
		})
	}
}

func TestRunnerTimeoutAndShutdown(t *testing.T) {
	ctx := t.Context()
	pool := jobsTestPool(t)
	insertJob(t, pool, "timeout", "@every 1h")
	registry := NewRegistry()
	if err := registry.Register("timeout", func(ctx context.Context, _ Job) error {
		<-ctx.Done()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runner := NewService(pool, registry, nil)
	id := jobID(t, runner, "timeout")
	// A deadline can expire before the handler starts. Both paths must
	// record the failed attempt and release its lease for the next retry.
	for i, timeout := range []time.Duration{20 * time.Millisecond, 0} {
		runner.timeout = timeout
		makeDue(t, runner, id)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		page, err := runner.ListRuns(ctx, id, 1, "")
		if err != nil || len(page.Items) != 1 || page.Items[0].Attempt != i+1 ||
			page.Items[0].Status != RunFailed || page.Items[0].Error != context.DeadlineExceeded.Error() {
			t.Fatalf("deadline %s: history=%+v err=%v", timeout, page.Items, err)
		}
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runner.Run(stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run shutdown error = %v", err)
	}
}

func TestIgnoringHandlerMayRunTwiceButStaleCompletionIsFenced(t *testing.T) {
	pool := jobsTestPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	insertJob(t, pool, "ignores-cancellation", "@every 1h")
	started := make(chan struct{})
	blocked, release := context.WithCancel(ctx)
	defer release()
	var calls atomic.Int32
	registry := NewRegistry()
	if err := registry.Register("ignores-cancellation", func(context.Context, Job) error {
		if calls.Add(1) == 1 {
			close(started)
			<-blocked.Done() // Deliberately ignores its own cancellation.
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first, second := NewService(pool, registry, nil), NewService(pool, registry, nil)
	firstCtx, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	done := make(chan error, 1)
	go func() { done <- first.RunOnce(firstCtx) }()
	select {
	case <-started:
		stopFirst()
	case err := <-done:
		t.Fatalf("first pass ended before handler entry: %v", err)
	case <-ctx.Done():
		t.Fatal("first handler did not start")
	}
	if _, err := pool.Exec(ctx, `update pgbase_meta.scheduled_jobs set lease_until=clock_timestamp()-interval '1 second' where name='ignores-cancellation'`); err != nil {
		t.Fatal(err)
	}
	if err := second.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want duplicated at-least-once execution", calls.Load())
	}
	release()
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
		return nil // Even a clean shutdown did not finish this occurrence.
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
