//go:build integration

package doctor

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRealtimeOutboxWarningsReportARetentionBacklog(t *testing.T) {
	ctx := context.Background()
	pool := newDoctorPool(t)
	warnings := func(retention time.Duration) []Finding {
		t.Helper()
		findings, err := RealtimeOutboxWarnings(ctx, pool, retention)
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	if got := warnings(0); len(got) != 0 {
		t.Fatalf("empty outbox: %+v", got)
	}
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.record_audit_events(event_id,actor_kind,actor_id,request_id,collection_id,collection_name,
 record_id,operation,schema_version,schema_digest,new_version,new_etag,changed_fields,input_hash,compatibility,committed_at)
 values('019551d0-e9c0-7000-8000-000000007501','anonymous',gen_random_uuid(),'doctor-outbox',gen_random_uuid(),'notes',gen_random_uuid(),'create',1,
 decode(repeat('aa',32),'hex'),1,'etag',array['title'],decode(repeat('bb',32),'hex'),'missing-idempotency-key',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.record_outbox(event_id,topic,collection_id,collection_name,record_id,operation,record_version,envelope,created_at)
 select event_id,'record.mutation.v1',collection_id,collection_name,record_id,operation,new_version,
 jsonb_build_object('version',1,'eventId',event_id::text,'collectionId',collection_id::text,'collectionName',collection_name,
 'recordId',record_id::text,'operation',operation,'recordVersion',new_version),committed_at
 from pgbase_meta.record_audit_events where request_id='doctor-outbox'`); err != nil {
		t.Fatal(err)
	}
	// A pending delivery is never subject to retention, however old.
	if got := warnings(0); len(got) != 0 {
		t.Fatalf("pending delivery: %+v", got)
	}
	if _, err := pool.Exec(ctx, `update pgbase_meta.outbox_delivery set delivered_at=timestamptz '2026-01-02T03:04:05Z'`); err != nil {
		t.Fatal(err)
	}
	got := warnings(0)
	if len(got) != 1 || got[0].Code != realtimeOutboxRetentionBehindCode || got[0].Severity != SeverityWarning {
		t.Fatalf("delivered row past retention: %+v", got)
	}
	for _, want := range []string{"back to 2026-01-02T03:04:05Z", "retention of 168h0m0s"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("message %q does not contain %q", got[0].Message, want)
		}
	}
	// A retention long enough to cover the row reports nothing.
	if got := warnings(100 * 365 * 24 * time.Hour); len(got) != 0 {
		t.Fatalf("row within retention: %+v", got)
	}
}
