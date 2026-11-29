package observability

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRealtimeOutboxPrunedCounterAcceptsOnlyNonNegativeCounts(t *testing.T) {
	metrics := NewMetrics(nil)
	metrics.Record(context.Background(), RealtimeOutboxPrunedEvent(3))
	metrics.Record(context.Background(), RealtimeOutboxPrunedEvent(0))
	metrics.Record(context.Background(), RealtimeOutboxPrunedEvent(-4))
	metrics.Record(context.Background(), Event{kind: EventKindCount, counter: Counter("unbounded"), count: 1})
	body := scrape(t, metrics, "token")
	assertContains(t, body,
		"pgbase_realtime_outbox_pruned_total 3",
		"pgbase_observability_dropped_events_total 2",
	)
	event := RealtimeOutboxPrunedEvent(7)
	if event.Kind() != EventKindCount || event.Counter() != CounterRealtimeOutboxPruned || event.Count() != 7 {
		t.Fatalf("count event getters returned unexpected values: %+v", event)
	}
}

func TestBackgroundGaugesAreSampledOncePerTTLAndHiddenOnFailure(t *testing.T) {
	metrics := NewMetrics(nil)
	if body := scrape(t, metrics, "token"); strings.Contains(body, "pgbase_realtime_outbox_pending") {
		t.Fatalf("background gauges exposed without a sampler:\n%s", body)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	metrics.background.now = func() time.Time { return now }
	oldest := now.Add(-90 * time.Second)
	backup := time.Unix(1_790_000_000, 0)
	calls := 0
	var failure error
	metrics.SetBackgroundSampler(func(ctx context.Context) (BackgroundState, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("background sample has no deadline")
		}
		return BackgroundState{RealtimePending: 4, RealtimeDead: 2, RealtimeOldestPending: &oldest, JobsFailing: 1, BackupLastSuccess: &backup}, failure
	})
	body := scrape(t, metrics, "token")
	assertContains(t, body,
		"pgbase_realtime_outbox_pending 4",
		"pgbase_realtime_outbox_dead 2",
		"pgbase_realtime_outbox_oldest_pending_age_seconds 90",
		"pgbase_jobs_failing 1",
		"pgbase_backup_last_success_timestamp_seconds 1.79e+09",
	)
	scrape(t, metrics, "token")
	if calls != 1 {
		t.Fatalf("sampler calls within the TTL = %d", calls)
	}
	now = now.Add(backgroundSampleTTL)
	failure = errors.New("database unavailable")
	if body := scrape(t, metrics, "token"); strings.Contains(body, "pgbase_realtime_outbox_pending") || calls != 2 {
		t.Fatalf("failed sample exposed gauges or was not taken (calls=%d):\n%s", calls, body)
	}
	// A failure is cached too, so a scrape storm does not retry the database.
	scrape(t, metrics, "token")
	if calls != 2 {
		t.Fatalf("sampler retried a failure within the TTL: calls=%d", calls)
	}
}
