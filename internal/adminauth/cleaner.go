package adminauth

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/authpolicy"
	"github.com/yakisoba0728/PgBase/internal/database"
)

const (
	cleanerAdvisoryLockKey int64 = 0x7067626173650004
	cleanerBatchSize             = int64(1000)
	cleanerRetention             = 24 * time.Hour
	cleanerInterval              = time.Hour
	cleanerRetryMin              = 100 * time.Millisecond
	cleanerRetryMax              = time.Minute
)

type Cleaner struct {
	pool        *database.Pool
	clock       Clock
	cleanFn     func(context.Context) error
	userCleanFn func(context.Context) error
	retryMin    time.Duration
	retryMax    time.Duration
	interval    time.Duration
	logger      *slog.Logger
}

func NewCleaner(pool *database.Pool, clock Clock, loggers ...*slog.Logger) *Cleaner {
	cleaner := &Cleaner{
		pool: pool, clock: normalizedClock(clock),
		retryMin: cleanerRetryMin, retryMax: cleanerRetryMax, interval: cleanerInterval,
	}
	if len(loggers) > 0 {
		cleaner.logger = loggers[0]
	}
	return cleaner
}

// SetUserCleanup installs the user credential sweep before Run starts.
func (c *Cleaner) SetUserCleanup(clean func(context.Context) error) {
	c.userCleanFn = clean
}

// Run cleans immediately, then repeats hourly until the context is canceled.
func (c *Cleaner) Run(ctx context.Context) error {
	if c == nil || (c.pool == nil && c.cleanFn == nil) {
		return fmt.Errorf("administrator authentication cleaner pool is nil")
	}
	retryMin, retryMax, interval := c.timings()
	delay := time.Duration(0)
	retry := retryMin
	for {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return ctx.Err()
			case <-timer.C:
			}
		}
		if err := c.cleanOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			delay = retry
			if c.logger != nil {
				c.logger.WarnContext(ctx, "authentication cleanup failed", "error", err, "retry_in", delay)
			}
			retry *= 2
			if retry > retryMax {
				retry = retryMax
			}
			continue
		}
		delay = interval
		retry = retryMin
	}
}

func (c *Cleaner) cleanOnce(ctx context.Context) error {
	if c.cleanFn != nil {
		return c.cleanFn(ctx)
	}
	return c.cleanDatabase(ctx)
}

func (c *Cleaner) cleanDatabase(ctx context.Context) error {
	cutoff := c.clock.Now().Add(-cleanerRetention)
	if err := c.deleteStale(ctx, cutoff, "rate limits", deleteStaleRateLimits); err != nil {
		return err
	}
	if err := c.deleteStale(ctx, cutoff, "sessions", deleteStaleSessions); err != nil {
		return err
	}
	for _, table := range []string{"admin_email_otps", "admin_password_resets"} {
		if err := authpolicy.DeleteExpiredRows(ctx, c.pool, table, "expires_at", 0); err != nil {
			return err
		}
	}
	if c.userCleanFn != nil {
		return c.userCleanFn(ctx)
	}
	return nil
}

const deleteStaleRateLimits = `
	with stale as (
		select ctid
		from pgbase_meta.admin_rate_limits
		where updated_at < $1
		  and (blocked_until is null or blocked_until <= statement_timestamp())
		order by updated_at, ctid
		limit $2
		for update skip locked
	)
	delete from pgbase_meta.admin_rate_limits as limits
	using stale
	where limits.ctid = stale.ctid`

const deleteStaleSessions = `
	with stale as (
		select ctid
		from pgbase_meta.admin_sessions
		where expires_at < $1 or (revoked_at is not null and revoked_at < $1)
		order by expires_at, ctid
		limit $2
		for update skip locked
	)
	delete from pgbase_meta.admin_sessions as sessions
	using stale
	where sessions.ctid = stale.ctid`

// Release the transaction and the cleaner lock after every bounded batch.
// Both the SQL limit and the decision to continue use the same batch size.
func (c *Cleaner) deleteStale(ctx context.Context, cutoff time.Time, kind, statement string) error {
	for {
		var deleted int64
		err := c.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", cleanerAdvisoryLockKey); err != nil {
				return fmt.Errorf("lock administrator authentication cleaner: %w", err)
			}
			tag, err := tx.Exec(ctx, statement, cutoff, cleanerBatchSize)
			if err != nil {
				return fmt.Errorf("delete stale administrator %s: %w", kind, err)
			}
			deleted = tag.RowsAffected()
			return nil
		})
		if err != nil || deleted < cleanerBatchSize {
			return err
		}
	}
}

func (c *Cleaner) timings() (time.Duration, time.Duration, time.Duration) {
	retryMin, retryMax, interval := c.retryMin, c.retryMax, c.interval
	if retryMin <= 0 {
		retryMin = cleanerRetryMin
	}
	if retryMax < retryMin {
		retryMax = retryMin
	}
	if interval <= 0 {
		interval = cleanerInterval
	}
	return retryMin, retryMax, interval
}
