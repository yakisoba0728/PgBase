package realtime

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

const (
	retentionBatchSize   = 1000
	retentionPassTimeout = time.Second
	// ReplayRetention is how long delivered events stay replayable by cursor.
	ReplayRetention = 24 * time.Hour
	// DefaultOutboxRetention is how long a delivered record_outbox row is kept
	// when no retention is configured. It is never shorter than the replay
	// window, because replay and deleted-ID resolution read these rows.
	DefaultOutboxRetention = 7 * 24 * time.Hour
	outboxPruneTimeout     = 2 * time.Second
)

// Prune removes a bounded committed prefix older than the retention window.
func (s *Service) Prune(ctx context.Context, retention time.Duration) error {
	_, err := s.pruneBatch(ctx, retention)
	return err
}

func (s *Service) pruneBatch(ctx context.Context, retention time.Duration) (int64, error) {
	if retention < time.Hour {
		return 0, ErrCursorInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
	defer cancel()
	var count int64
	err := s.withDeliveryLock(ctx, func(tx pgx.Tx) error {
		// Inspect only the leading bounded sequence window, even when every
		// retained event is fresh. A clock correction can make timestamps
		// non-monotonic; stop at the first unexpired sequence so the global
		// replay floor never crosses a retained event.
		return tx.QueryRow(ctx, `WITH candidates AS MATERIALIZED (
   SELECT sequence,delivered_at>=statement_timestamp()-make_interval(secs=>$1) AS keep
   FROM pgbase_meta.realtime_events ORDER BY sequence LIMIT $2
  ), boundary AS (SELECT min(sequence) FILTER (WHERE keep) AS first_retained FROM candidates),
  deleted AS (
   DELETE FROM pgbase_meta.realtime_events events USING candidates,boundary
   WHERE events.sequence=candidates.sequence AND NOT candidates.keep
   AND (boundary.first_retained IS NULL OR candidates.sequence<boundary.first_retained)
   RETURNING events.sequence
  ) UPDATE pgbase_meta.realtime_retention
  SET floor_sequence=GREATEST(floor_sequence,COALESCE((SELECT max(sequence) FROM deleted),0))
  WHERE singleton RETURNING (SELECT count(*) FROM deleted)`, retention.Seconds(), retentionBatchSize).Scan(&count)
	})
	return count, err
}

// SetOutboxRetention sets how long a delivered record_outbox row is kept after
// delivery. It must be at least the replay window: replay joins retained
// events to their outbox rows, and a deleted text ID is resolved from them.
// Call it before Run.
func (s *Service) SetOutboxRetention(retention time.Duration) error {
	if retention == 0 {
		retention = DefaultOutboxRetention
	}
	if retention < ReplayRetention {
		return ErrInvalidRetention
	}
	s.outboxRetention = retention
	return nil
}

// OutboxRetention reports the configured delivered-outbox retention.
func (s *Service) OutboxRetention() time.Duration {
	if s.outboxRetention <= 0 {
		return DefaultOutboxRetention
	}
	return s.outboxRetention
}

// PruneOutbox removes one bounded batch of delivered outbox rows older than
// the outbox retention and reports how many it removed.
func (s *Service) PruneOutbox(ctx context.Context) (int64, error) {
	return s.pruneOutboxBatch(ctx)
}

// pruneOutboxBatch deletes the oldest delivered outbox rows that have left the
// replay window. It takes the delivery lock, so no publication can insert a
// realtime event for a row while it is deleted. Pending and dead deliveries
// have no delivered_at and are never candidates; rows still referenced by a
// retained realtime event are skipped until realtime retention removes that
// event. Delivery markers are removed with their rows by cascade. Audit events
// are append-only and are kept.
func (s *Service) pruneOutboxBatch(ctx context.Context) (int64, error) {
	retention := s.OutboxRetention()
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, outboxPruneTimeout)
	defer cancel()
	var count int64
	err := s.withDeliveryLock(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `WITH candidates AS MATERIALIZED (
   SELECT d.event_id FROM pgbase_meta.outbox_delivery d
   WHERE d.delivered_at IS NOT NULL AND d.delivered_at<statement_timestamp()-make_interval(secs=>$1)
   AND NOT EXISTS (SELECT 1 FROM pgbase_meta.realtime_events e WHERE e.event_id=d.event_id)
   ORDER BY d.delivered_at,d.event_id LIMIT $2
  ) DELETE FROM pgbase_meta.record_outbox o USING candidates c WHERE o.event_id=c.event_id`, retention.Seconds(), retentionBatchSize)
		if err != nil {
			return err
		}
		count = tag.RowsAffected()
		return nil
	})
	s.recordOutboxPrune(ctx, count, err, time.Since(started))
	return count, err
}

func (s *Service) recordOutboxPrune(ctx context.Context, rows int64, err error, duration time.Duration) {
	if s.recorder == nil {
		return
	}
	outcome := observability.OutcomeSuccess
	if err != nil {
		outcome = observability.OutcomeFailure
		if errors.Is(err, context.Canceled) {
			outcome = observability.OutcomeCanceled
		}
	}
	s.recorder.Record(ctx, observability.OperationEvent(observability.OperationRealtimeOutboxPrune, outcome, duration))
	if rows > 0 {
		s.recorder.Record(ctx, observability.RealtimeOutboxPrunedEvent(rows))
	}
}
