package userauth

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type rateLimitBucket struct {
	hash          []byte
	limit         int
	window, block time.Duration
}

func (bucket rateLimitBucket) withPolicy(policy RatePolicy) rateLimitBucket {
	if bucket.window <= 0 {
		bucket.window = policy.Window
	}
	if bucket.block <= 0 {
		bucket.block = policy.Block
	}
	return bucket
}

func advisoryKey(hash []byte) int64 { return int64(binary.BigEndian.Uint64(hash[:8])) }

// Lock in the same order for every caller without rearranging the caller's
// slice. Some flows still apply their updates in the supplied order.
func orderedRateBuckets(buckets []rateLimitBucket) []rateLimitBucket {
	if len(buckets) < 2 {
		return buckets
	}
	ordered := slices.Clone(buckets)
	slices.SortFunc(ordered, func(a, b rateLimitBucket) int {
		return cmp.Compare(advisoryKey(a.hash), advisoryKey(b.hash))
	})
	return ordered
}

func tryLockRateBuckets(ctx context.Context, tx pgx.Tx, ordered []rateLimitBucket) error {
	for _, bucket := range ordered {
		var acquired bool
		if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, advisoryKey(bucket.hash)).Scan(&acquired); err != nil {
			return err
		}
		if !acquired {
			return ErrRateLimited
		}
	}
	return nil
}

func (s *Service) consumeRateLimit(ctx context.Context, hash []byte, limit int, now time.Time, durations ...time.Duration) error {
	if err := s.ensureNotBlocked(ctx, hash, now); err != nil {
		return err
	}
	bucket := rateLimitBucket{hash: hash, limit: limit}
	if len(durations) == 2 {
		bucket.window, bucket.block = durations[0], durations[1]
	}
	return s.recordRateLimits(ctx, []rateLimitBucket{bucket}, now, "record user rate limit")
}

func (s *Service) ensureNotBlocked(ctx context.Context, hash []byte, now time.Time) error {
	var blocked bool
	err := s.pool.QueryRow(ctx, `select coalesce((select blocked_until>$2 from pgbase_meta.user_auth_rate_limits where subject_hash=$1),false)`, hash, now).Scan(&blocked)
	if err != nil {
		return fmt.Errorf("read user rate limit: %w", err)
	}
	if blocked {
		return ErrRateLimited
	}
	return nil
}

func (s *Service) ensureBucketsNotBlocked(ctx context.Context, buckets []rateLimitBucket, now time.Time) error {
	for _, bucket := range buckets {
		if err := s.ensureNotBlocked(ctx, bucket.hash, now); err != nil {
			return err
		}
	}
	return nil
}

// recordFailures advances every applicable failure bucket in one transaction.
// Stable non-blocking advisory locks serialize decisions across server
// instances without allowing one contended subject to hold another lock while
// waiting. Successful authentication deliberately does not clear account
// history; signals decay when the configured window rolls over.
func (s *Service) recordFailures(ctx context.Context, buckets []rateLimitBucket, now time.Time) error {
	return s.recordRateLimits(ctx, buckets, now, "record user rate limits")
}

func (s *Service) recordRateLimits(ctx context.Context, buckets []rateLimitBucket, now time.Time, operation string) error {
	policy := s.currentRatePolicy()
	ordered := orderedRateBuckets(buckets)
	var blocked bool
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := tryLockRateBuckets(ctx, tx, ordered); err != nil {
			return err
		}
		blocked = false
		for _, bucket := range buckets {
			bucket = bucket.withPolicy(policy)
			bucketBlocked, err := recordFailureInTx(ctx, tx, bucket, now)
			if err != nil {
				return err
			}
			blocked = blocked || bucketBlocked
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if blocked {
		return ErrRateLimited
	}
	return nil
}

func recordFailureInTx(ctx context.Context, tx pgx.Tx, bucket rateLimitBucket, now time.Time) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, `
		insert into pgbase_meta.user_auth_rate_limits as r
			(subject_hash,window_started_at,failures,blocked_until,updated_at)
		values ($1,$2,1,null,$2)
		on conflict(subject_hash) do update set
			window_started_at = case when r.window_started_at <= $2-make_interval(secs=>$4) then $2 else r.window_started_at end,
			failures = case when r.window_started_at <= $2-make_interval(secs=>$4) then 1 else r.failures+1 end,
			blocked_until = case
				when (case when r.window_started_at <= $2-make_interval(secs=>$4) then 1 else r.failures+1 end) >= $3
				then $2+make_interval(secs=>$5) else r.blocked_until end,
			updated_at = $2
		returning coalesce(blocked_until>$2,false)`, bucket.hash, now, bucket.limit, int64(bucket.window.Seconds()), int64(bucket.block.Seconds())).Scan(&blocked)
	return blocked, err
}

// failureReservation is one credential attempt's charge against its failure
// buckets, taken before the credential is checked. Checking a budget first and
// recording the failure afterwards lets every concurrent attempt that passed
// the check be evaluated, so a burst of wrong guesses overshoots the limit;
// charging first means no more than limit attempts can be in flight or failed
// before the bucket blocks. The attempt then either keeps the charge (it
// failed) or refunds it, which also lifts a block that only the charge itself
// set.
type failureReservation struct {
	service *Service
	now     time.Time
	charges []failureCharge
	blocked bool
	settled bool
}

type failureCharge struct {
	hash            []byte
	windowStartedAt time.Time
	// blockedUntil is the block this charge set, nil when it set none;
	// previousBlock is the expired block it replaced.
	blockedUntil, previousBlock *time.Time
}

// failureWindow is the locked database row. charge snapshots both sides
// of a block change so refund can conditionally undo only this attempt.
type failureWindow struct {
	started      time.Time
	failures     int
	blockedUntil *time.Time
}

func (w *failureWindow) charge(bucket rateLimitBucket, now time.Time) (failureCharge, error) {
	if w.blockedUntil != nil && w.blockedUntil.After(now) {
		return failureCharge{}, ErrRateLimited
	}
	if !w.started.After(now.Add(-bucket.window)) {
		w.started, w.failures = now, 0
	}
	w.started = w.started.Truncate(time.Microsecond)
	w.failures++
	charge := failureCharge{hash: bucket.hash, windowStartedAt: w.started, previousBlock: w.blockedUntil}
	if w.failures >= bucket.limit {
		until := now.Add(bucket.block).Truncate(time.Microsecond)
		w.blockedUntil, charge.blockedUntil = &until, &until
	}
	return charge, nil
}

func reserveFailureInTx(ctx context.Context, tx pgx.Tx, bucket rateLimitBucket, now time.Time) (failureCharge, error) {
	if _, err := tx.Exec(ctx, `
		insert into pgbase_meta.user_auth_rate_limits(subject_hash,window_started_at,failures,blocked_until,updated_at)
		values ($1,$2,0,null,$2) on conflict(subject_hash) do nothing`, bucket.hash, now); err != nil {
		return failureCharge{}, err
	}
	var state failureWindow
	if err := tx.QueryRow(ctx, `
		select window_started_at,failures,blocked_until from pgbase_meta.user_auth_rate_limits
		where subject_hash=$1 for update`, bucket.hash).Scan(&state.started, &state.failures, &state.blockedUntil); err != nil {
		return failureCharge{}, err
	}
	charge, err := state.charge(bucket, now)
	if err != nil {
		return failureCharge{}, err
	}
	_, err = tx.Exec(ctx, `
		update pgbase_meta.user_auth_rate_limits
		set window_started_at=$2,failures=$3,blocked_until=$4,updated_at=$5
		where subject_hash=$1`, bucket.hash, state.started, state.failures, state.blockedUntil, now)
	return charge, err
}

// reserveFailures charges one failure to every bucket in one transaction, or
// returns ErrRateLimited without charging any when a bucket is blocked. The
// charge that reaches a bucket's limit blocks it at once, so concurrent
// attempts are refused while it is in flight. Rows are locked in a stable
// order, so attempts sharing buckets cannot deadlock.
func (s *Service) reserveFailures(ctx context.Context, buckets []rateLimitBucket, now time.Time) (*failureReservation, error) {
	policy := s.currentRatePolicy()
	ordered := orderedRateBuckets(buckets)
	reservation := &failureReservation{service: s, now: now}
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		reservation.charges, reservation.blocked = nil, false
		for _, bucket := range ordered {
			charge, err := reserveFailureInTx(ctx, tx, bucket.withPolicy(policy), now)
			if err != nil {
				return err
			}
			reservation.blocked = reservation.blocked || charge.blockedUntil != nil
			reservation.charges = append(reservation.charges, charge)
		}
		return nil
	})
	if errors.Is(err, ErrRateLimited) {
		return nil, ErrRateLimited
	}
	if err != nil {
		return nil, fmt.Errorf("reserve user rate limits: %w", err)
	}
	return reservation, nil
}

// fail keeps the charge as a recorded failure. Like recordFailures it returns
// ErrRateLimited when that failure reached a bucket's limit.
func (r *failureReservation) fail() error {
	if r == nil || r.settled {
		return nil
	}
	r.settled = true
	if r.blocked {
		return ErrRateLimited
	}
	return nil
}

// refund withdraws the charge of an attempt that did not fail: a success, a
// step change such as an MFA challenge, or an internal error. It is a no-op
// after fail or a previous refund, so callers can defer it. A refund that
// cannot be written leaves the charge counted, which only errs toward the
// limit.
func (r *failureReservation) refund(ctx context.Context) {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	refundCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = r.service.pool.InTx(refundCtx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, charge := range r.charges {
			// A window that rolled over since the charge already forgot it.
			if _, err := tx.Exec(refundCtx, `
				update pgbase_meta.user_auth_rate_limits set
					failures=greatest(failures-1,0),
					blocked_until=case when $3::timestamptz is not null and blocked_until=$3 then $4 else blocked_until end,
					updated_at=$5
				where subject_hash=$1 and window_started_at=$2`, charge.hash, charge.windowStartedAt, charge.blockedUntil, charge.previousBlock, r.now); err != nil {
				return err
			}
		}
		return nil
	})
}
