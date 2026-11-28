package observability

import (
	"context"
	"testing"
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
