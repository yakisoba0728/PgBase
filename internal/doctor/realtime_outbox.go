package doctor

import (
	"context"
	"fmt"
	"time"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/realtime"
)

const realtimeOutboxRetentionBehindCode = "realtime_outbox_retention_behind"

// realtimeOutboxRetentionGrace is how far past its retention the oldest
// delivered outbox row may be before the backlog is reported. A running
// server prunes every minute in bounded batches, so a day past retention
// means pruning has not kept up or no server has been running.
const realtimeOutboxRetentionGrace = 24 * time.Hour

// RealtimeOutboxWarnings reports delivered record_outbox rows that have
// outlived their retention. These rows hold full record snapshots, including
// hidden fields and the last values of deleted records, so a stalled
// retention is both a storage and a data-erasure concern. The check reads the
// oldest delivered marker from outbox_delivery_delivered_idx instead of
// counting rows. retention is the configured outbox retention; zero or less
// means the default.
func RealtimeOutboxWarnings(ctx context.Context, db database.DBTX, retention time.Duration) ([]Finding, error) {
	if retention <= 0 {
		retention = realtime.DefaultOutboxRetention
	}
	var exists bool
	if err := db.QueryRow(ctx, `select pg_catalog.to_regclass('pgbase_meta.outbox_delivery') is not null`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("inspect outbox delivery table: %w", err)
	}
	if !exists {
		return []Finding{}, nil
	}
	var oldest *time.Time
	var now time.Time
	if err := db.QueryRow(ctx, `select (select delivered_at from pgbase_meta.outbox_delivery
		where delivered_at is not null order by delivered_at limit 1), statement_timestamp()`).Scan(&oldest, &now); err != nil {
		return nil, fmt.Errorf("inspect delivered outbox age: %w", err)
	}
	if oldest == nil || now.Sub(*oldest) <= retention+realtimeOutboxRetentionGrace {
		return []Finding{}, nil
	}
	return []Finding{warning(realtimeOutboxRetentionBehindCode, fmt.Sprintf(
		"The record outbox keeps delivered events back to %s, longer than its retention of %s. Outbox rows hold "+
			"full record snapshots, so storage grows and deleted values stay readable until retention catches up. "+
			"Look for \"record outbox retention deferred\" in the server log; a running server prunes delivered "+
			"events in bounded batches (see docs/realtime.md#outbox-retention)",
		oldest.UTC().Format(time.RFC3339), retention))}, nil
}
