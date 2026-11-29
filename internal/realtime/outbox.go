package realtime

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errLeaseLost = errors.New("outbox lease lost")

const (
	deliveryLock         int64 = 704712092
	retentionBatchSize         = 1000
	retentionPassTimeout       = time.Second
	// maximumImmediatePasses bounds how many full batches run back to back
	// before the worker waits for its next poll.
	maximumImmediatePasses = 20
	// ReplayRetention is how long delivered events stay replayable by cursor.
	ReplayRetention = 24 * time.Hour
	// DefaultOutboxRetention is how long a delivered record_outbox row is kept
	// when no retention is configured. It is never shorter than the replay
	// window, because replay and deleted-ID resolution read these rows.
	DefaultOutboxRetention = 7 * 24 * time.Hour
	outboxPruneTimeout     = 2 * time.Second
)

// Both discovery and predecessor ordering are bounded by the pending delivery
// queue, never lifetime outbox history. The database enqueues at outbox commit;
// a dead or leased earlier version still blocks a later version of that record.
const claimPendingQuery = `WITH pending AS (
 SELECT d.event_id FROM pgbase_meta.outbox_delivery d
 WHERE d.delivered_at IS NULL AND d.dead_at IS NULL
 AND d.available_at<=clock_timestamp() AND (d.lease_until IS NULL OR d.lease_until<clock_timestamp())
 AND NOT EXISTS (SELECT 1 FROM pgbase_meta.outbox_delivery prior
  WHERE prior.collection_id=d.collection_id AND prior.record_id=d.record_id
  AND prior.record_version<d.record_version AND prior.delivered_at IS NULL)
 ORDER BY d.available_at,d.event_id FOR UPDATE OF d SKIP LOCKED LIMIT 100
) UPDATE pgbase_meta.outbox_delivery d SET lease_token=$1,lease_until=clock_timestamp()+interval '30 seconds',
 attempts=attempts+1 FROM pending WHERE d.event_id=pending.event_id RETURNING d.event_id`

type claim struct{ id, token uuid.UUID }

// Run retries transient database failures; each failed lease is eventually
// reclaimed after expiry. Payloads and database errors never enter logs.
func (s *Service) Run(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	maintenance := time.NewTicker(time.Minute)
	defer maintenance.Stop()
	prunePending := true
	immediate := 0
	for {
		var backlog bool
		prunePending, backlog = s.runPass(ctx, prunePending)
		// A full batch means more events are probably waiting: deliver them at
		// once instead of one batch per poll, yielding to the poll after a
		// bounded run of passes so a flood cannot monopolize the worker.
		if backlog && immediate < maximumImmediatePasses {
			immediate++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-maintenance.C:
				prunePending = true
			default:
			}
			continue
		}
		immediate = 0
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-maintenance.C:
			prunePending = true
		}
	}
}

// A backlog gets one bounded cleanup transaction per delivery pass. This keeps
// delivery moving during catch-up without limiting retention to one batch per
// minute or creating an unbounded maintenance loop. Errors wait for the next
// maintenance tick; a full batch continues on the next pass. backlog reports
// a fully claimed and delivered batch, so more events are probably pending.
func (s *Service) runPass(ctx context.Context, prunePending bool) (morePrune, backlog bool) {
	claimed, err := s.deliver(ctx)
	if err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "outbox delivery deferred")
	}
	backlog = err == nil && claimed >= batchSize
	if !prunePending || ctx.Err() != nil {
		return false, backlog
	}
	deleted, err := s.pruneBatch(ctx, ReplayRetention)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "realtime retention deferred")
		}
		return false, backlog
	}
	pruned, err := s.pruneOutboxBatch(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "record outbox retention deferred")
		}
		return false, backlog
	}
	return deleted == retentionBatchSize || pruned == retentionBatchSize, backlog
}

func (s *Service) Deliver(ctx context.Context) error {
	_, err := s.deliver(ctx)
	return err
}

// deliver publishes one claimed batch and reports how many events it claimed.
func (s *Service) deliver(ctx context.Context) (int, error) {
	claims, err := s.claim(ctx)
	if err != nil {
		return 0, err
	}
	if len(claims) > 1 {
		if err := s.publishBatch(ctx, claims); err == nil {
			return len(claims), nil
		}
		if ctx.Err() != nil {
			return len(claims), ctx.Err()
		}
		// A bad event should retain its own retry state without blocking the rest.
	}
	var result error
	for _, item := range claims {
		if err := s.publish(ctx, item); err != nil && !errors.Is(err, errLeaseLost) {
			if ctx.Err() != nil {
				return len(claims), ctx.Err()
			}
			_, retryErr := s.pool.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET
    lease_token=NULL, lease_until=NULL,
    available_at=clock_timestamp()+make_interval(secs=>LEAST(300,power(2,LEAST(attempts,8))::integer)),
    dead_at=CASE WHEN attempts>=10 THEN clock_timestamp() ELSE NULL END
    WHERE event_id=$1 AND lease_token=$2 AND delivered_at IS NULL`, item.id, item.token)
			result = errors.Join(result, err, retryErr)
		}
	}
	return len(claims), result
}

// claimTxOptions skips the WAL flush for a lease. Nothing leaves the database
// between claim and publication, and the publication's synchronous commit
// flushes the earlier claim record too. A crash can lose only an unpublished
// lease and its attempt count, which makes the event claimable again.
var claimTxOptions = pgx.TxOptions{BeginQuery: "begin; set local synchronous_commit = off"}

func (s *Service) claim(ctx context.Context) ([]claim, error) {
	result := make([]claim, 0, batchSize)
	err := s.pool.InTx(ctx, claimTxOptions, func(tx pgx.Tx) error {
		token := uuid.New()
		rows, err := tx.Query(ctx, claimPendingQuery, token)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			result = append(result, claim{id, token})
		}
		return rows.Err()
	})
	return result, err
}

// publishBatch holds the same sequence lock through one durable commit for
// a claim pass. A claim contains at most one version of any record.
func (s *Service) publishBatch(ctx context.Context, claims []claim) error {
	ids := make([]uuid.UUID, len(claims))
	for i, item := range claims {
		ids[i] = item.id
	}
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, deliveryLock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH leased AS MATERIALIZED (
		 SELECT d.event_id, claimed.position
		 FROM unnest($1::uuid[]) WITH ORDINALITY AS claimed(event_id,position)
		 JOIN pgbase_meta.outbox_delivery d USING (event_id)
		 WHERE d.lease_token=$2 AND d.lease_until>clock_timestamp() AND d.delivered_at IS NULL
		 FOR UPDATE OF d
		), published AS (
		 INSERT INTO pgbase_meta.realtime_events(event_id,owner_user_id,collection_id,collection_name,record_id,operation,record_version,delivered_at)
		 SELECT o.event_id,o.owner_user_id,o.collection_id,o.collection_name,o.record_id,o.operation,o.record_version,clock_timestamp()
		 FROM leased l JOIN pgbase_meta.record_outbox o USING (event_id) ORDER BY l.position
		 ON CONFLICT (event_id) DO NOTHING
		)
		UPDATE pgbase_meta.outbox_delivery d SET delivered_at=clock_timestamp(),lease_token=NULL,lease_until=NULL
		FROM leased l WHERE d.event_id=l.event_id`, ids, claims[0].token)
		return err
	})
}

func (s *Service) publish(ctx context.Context, item claim) error {
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, deliveryLock); err != nil {
			return err
		}
		var valid bool
		err := tx.QueryRow(ctx, `SELECT lease_token=$2 AND lease_until>clock_timestamp() AND delivered_at IS NULL
   FROM pgbase_meta.outbox_delivery WHERE event_id=$1 FOR UPDATE`, item.id, item.token).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return errLeaseLost
		}
		if _, err := tx.Exec(ctx, `INSERT INTO pgbase_meta.realtime_events(event_id,owner_user_id,collection_id,
			collection_name,record_id,operation,record_version,delivered_at)
			SELECT event_id,owner_user_id,collection_id,collection_name,record_id,operation,record_version,clock_timestamp()
   FROM pgbase_meta.record_outbox WHERE event_id=$1 ON CONFLICT (event_id) DO NOTHING`, item.id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET delivered_at=clock_timestamp(),lease_token=NULL,lease_until=NULL WHERE event_id=$1`, item.id)
		return err
	})
}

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
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, deliveryLock); err != nil {
			return err
		}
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
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, deliveryLock); err != nil {
			return err
		}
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
