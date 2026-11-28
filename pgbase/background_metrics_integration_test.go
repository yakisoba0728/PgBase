//go:build integration

package pgbase

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/realtime"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

func TestBackgroundSamplerReadsDeliveryJobAndBackupState(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	if err := migrate.New(pool, logger).Up(ctx); err != nil {
		t.Fatal(err)
	}
	sample := backgroundSampler(pool, realtime.NewService(pool, logger))
	empty, err := sample(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if empty.RealtimePending != 0 || empty.RealtimeDead != 0 || empty.JobsFailing != 0 || empty.BackupLastSuccess != nil || empty.RealtimeOldestPending != nil {
		t.Fatalf("empty state = %+v", empty)
	}

	for index := range 3 {
		if _, err := pool.Exec(ctx, `WITH audit AS (
 INSERT INTO pgbase_meta.record_audit_events(event_id,actor_kind,actor_id,request_id,collection_id,collection_name,
 record_id,operation,schema_version,schema_digest,new_version,new_etag,changed_fields,input_hash,compatibility,committed_at)
 VALUES(gen_random_uuid(),'anonymous',gen_random_uuid(),'background-metrics',gen_random_uuid(),'notes',gen_random_uuid(),'create',1,
 decode(repeat('aa',32),'hex'),1,'etag',ARRAY['title'],decode(repeat('bb',32),'hex'),'missing-idempotency-key',now())
 RETURNING *
) INSERT INTO pgbase_meta.record_outbox(event_id,topic,collection_id,collection_name,record_id,operation,record_version,envelope,created_at)
 SELECT event_id,'record.mutation.v1',collection_id,collection_name,record_id,operation,new_version,
 jsonb_build_object('version',1,'eventId',event_id::text,'collectionId',collection_id::text,'collectionName',collection_name,
 'recordId',record_id::text,'operation',operation,'recordVersion',new_version),now()-make_interval(mins=>$1)
 FROM audit`, 10*(index+1)); err != nil {
			t.Fatal(err)
		}
	}
	// One of the three events stopped retrying.
	if _, err := pool.Exec(ctx, `UPDATE pgbase_meta.outbox_delivery SET dead_at=now(),attempts=10
 WHERE event_id=(SELECT event_id FROM pgbase_meta.outbox_delivery ORDER BY event_id LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO pgbase_meta.scheduled_jobs(id,name,schedule,next_run_at,last_error,attempts,enabled)
 VALUES($1,'failing','@every 1h',now(),'boom',1,true),($2,'failing-disabled','@every 1h',now(),'boom',1,false),($3,'healthy','@every 1h',now(),NULL,0,true)`,
		uuid.New(), uuid.New(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	published := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO pgbase_meta.backup_storage_operations(backup_id,settings_revision,status,updated_at)
 VALUES($1,1,'committed',$2),($3,1,'committed',$2::timestamptz-interval '1 day'),($4,1,'pending',$2::timestamptz+interval '1 hour')`,
		uuid.New(), published, uuid.New(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	state, err := sample(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.RealtimePending != 2 || state.RealtimeDead != 1 || state.JobsFailing != 1 ||
		state.BackupLastSuccess == nil || !state.BackupLastSuccess.Equal(published) ||
		state.RealtimeOldestPending == nil || time.Since(*state.RealtimeOldestPending) < 15*time.Minute {
		t.Fatalf("state = %+v", state)
	}
}
