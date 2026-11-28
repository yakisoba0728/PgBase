//go:build integration

package realtime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

type capturedEvents struct {
	mu     sync.Mutex
	events []observability.Event
}

func (c *capturedEvents) Record(_ context.Context, event observability.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

func TestOutboxRetentionPrunesOnlyDeliveredRowsOutsideTheReplayWindow(t *testing.T) {
	s, user, collection := realtimeFixture(t)
	ctx := t.Context()
	recorder := &capturedEvents{}
	s.SetRecorder(recorder)
	if err := s.SetOutboxRetention(23 * time.Hour); !errors.Is(err, ErrInvalidRetention) {
		t.Fatalf("retention shorter than replay = %v", err)
	}
	if err := s.SetOutboxRetention(30 * 24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	expired, replayable, fresh := seedEvent(t, s, user, collection), seedEvent(t, s, user, collection), seedEvent(t, s, user, collection)
	if err := s.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	dead, pending := seedEvent(t, s, user, collection), seedEvent(t, s, user, collection)
	if _, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET attempts=10,dead_at=clock_timestamp()-interval '20 days',available_at=clock_timestamp()-interval '20 days' WHERE event_id=$1`, dead); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET available_at=clock_timestamp()-interval '20 days' WHERE event_id=$1`, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET delivered_at=clock_timestamp()-interval '10 days' WHERE event_id=ANY($1)`, []uuid.UUID{expired, replayable}); err != nil {
		t.Fatal(err)
	}
	// Only the first event leaves the replay window; the second stays
	// replayable, so its outbox row must survive whatever its delivery age.
	if _, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.realtime_events SET delivered_at=clock_timestamp()-interval '10 days' WHERE event_id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, ReplayRetention); err != nil {
		t.Fatal(err)
	}

	// Ten days is still inside a 30-day outbox retention.
	if pruned, err := s.PruneOutbox(ctx); err != nil || pruned != 0 {
		t.Fatalf("prune inside retention = %d, %v", pruned, err)
	}
	if err := s.SetOutboxRetention(0); err != nil || s.OutboxRetention() != DefaultOutboxRetention {
		t.Fatalf("default retention = %s, %v", s.OutboxRetention(), err)
	}
	if pruned, err := s.PruneOutbox(ctx); err != nil || pruned != 1 {
		t.Fatalf("prune past retention = %d, %v", pruned, err)
	}
	retained := func(event uuid.UUID) (outbox, delivery, audit bool) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM pgbase_meta.record_outbox WHERE event_id=$1),
 EXISTS(SELECT 1 FROM pgbase_meta.outbox_delivery WHERE event_id=$1),
 EXISTS(SELECT 1 FROM pgbase_meta.record_audit_events WHERE event_id=$1)`, event).Scan(&outbox, &delivery, &audit); err != nil {
			t.Fatal(err)
		}
		return outbox, delivery, audit
	}
	if outbox, delivery, audit := retained(expired); outbox || delivery || !audit {
		t.Fatalf("expired event: outbox=%t delivery=%t audit=%t", outbox, delivery, audit)
	}
	for name, event := range map[string]uuid.UUID{"replayable": replayable, "fresh": fresh, "dead": dead, "pending": pending} {
		if outbox, delivery, audit := retained(event); !outbox || !delivery || !audit {
			t.Fatalf("%s event lost: outbox=%t delivery=%t audit=%t", name, outbox, delivery, audit)
		}
	}
	// The replayable event is still served from its retained outbox row.
	floor := int64(0)
	if err := s.pool.QueryRow(ctx, `SELECT floor_sequence FROM pgbase_meta.realtime_retention WHERE singleton`).Scan(&floor); err != nil {
		t.Fatal(err)
	}
	events, _, err := s.Read(ctx, user, "notes", &floor)
	if err != nil || len(events) != 2 || events[0].EventID != replayable || events[1].EventID != fresh {
		t.Fatalf("replay after outbox retention = %v, %v", events, err)
	}

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var operations, prunedRows int64
	for _, event := range recorder.events {
		switch event.Kind() {
		case observability.EventKindOperation:
			if event.Operation() != observability.OperationRealtimeOutboxPrune || event.Outcome() != observability.OutcomeSuccess {
				t.Fatalf("unexpected operation event %+v", event)
			}
			operations++
		case observability.EventKindCount:
			prunedRows += event.Count()
		}
	}
	if operations != 2 || prunedRows != 1 {
		t.Fatalf("telemetry operations=%d pruned=%d", operations, prunedRows)
	}
}

func TestOutboxRetentionRunsInTheDeliveryWorkerPass(t *testing.T) {
	s, user, collection := realtimeFixture(t)
	ctx := t.Context()
	event := seedEvent(t, s, user, collection)
	if err := s.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.realtime_events SET delivered_at=clock_timestamp()-interval '8 days';
 UPDATE pgbase_meta.outbox_delivery SET delivered_at=clock_timestamp()-interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	if pending, _ := s.runPass(ctx, true); pending {
		t.Fatal("a partial batch reported more retention work")
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pgbase_meta.record_outbox WHERE event_id=$1)`, event).Scan(&exists); err != nil || exists {
		t.Fatalf("worker pass kept an expired outbox row: exists=%t error=%v", exists, err)
	}
}
