package userauth

import (
	"errors"
	"testing"
	"time"
)

func TestFailureWindowChargeBoundaries(t *testing.T) {
	now := time.Unix(1731528600, 123456789).UTC()
	bucket := rateLimitBucket{limit: 2, window: time.Minute, block: 3 * time.Minute}
	expired := now
	w := failureWindow{started: now.Add(-bucket.window), failures: 8, blockedUntil: &expired}
	charge, err := w.charge(bucket, now)
	if err != nil || w.failures != 1 || w.started != now.Truncate(time.Microsecond) {
		t.Fatalf("charge at exact window reset = %+v, %v", w, err)
	}
	if charge.windowStartedAt != w.started || charge.blockedUntil != nil || charge.previousBlock != &expired {
		t.Fatalf("wrong refund data at reset: %+v", charge)
	}
	charge, err = w.charge(bucket, now)
	if err != nil || w.failures != 2 || w.blockedUntil == nil || *w.blockedUntil != now.Add(bucket.block).Truncate(time.Microsecond) {
		t.Fatalf("charge at threshold = %+v, %v", w, err)
	}
	if charge.blockedUntil != w.blockedUntil || charge.previousBlock != &expired {
		t.Fatalf("refund lost block transition: %+v", charge)
	}
	before := w
	if _, err := w.charge(bucket, now.Add(bucket.window)); !errors.Is(err, ErrRateLimited) || w != before {
		t.Fatalf("a new window must preserve an active block, got %+v, %v", w, err)
	}
}

func TestRateBucketsPreserveOrderAndOverrides(t *testing.T) {
	policy := RatePolicy{Window: time.Hour, Block: time.Minute}
	buckets := []rateLimitBucket{
		{hash: []byte("aaaaaaaa"), limit: 5, window: time.Second},
		{hash: []byte("AAAAAAAA"), limit: 3, block: time.Second},
	}
	ordered := orderedRateBuckets(buckets)
	if buckets[0].limit != 5 || ordered[0].limit != 3 || ordered[1].limit != 5 {
		t.Fatalf("lock order changed charge order: original %+v, ordered %+v", buckets, ordered)
	}
	first, second := ordered[0].withPolicy(policy), ordered[1].withPolicy(policy)
	if first.window != time.Hour || first.block != time.Second || second.window != time.Second || second.block != time.Minute {
		t.Fatalf("bucket overrides lost: %+v, %+v", first, second)
	}
}
