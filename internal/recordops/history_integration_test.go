//go:build integration

package recordops

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
)

func TestRecordHistoryListsCommittedChangesNewestFirst(t *testing.T) {
	pool, _, records, principal := newRecordOperationsTest(t)
	ctx := recordOperationsTestContext(t)
	created, err := records.Create(ctx, CreateRequest{Principal: principal, RequestID: "history_create_1", Collection: "records",
		Input: map[string]json.RawMessage{"title": json.RawMessage(`"first"`)}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.InternalID
	updated, err := records.Update(ctx, UpdateRequest{Principal: principal, RequestID: "history_update_1", Collection: "records", ID: id,
		Input:   map[string]json.RawMessage{"title": json.RawMessage(`"second"`), "count": json.RawMessage(`4`)},
		IfMatch: EntityTagSet{Present: true, Values: []string{created.Record.ETag}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Delete(ctx, DeleteRequest{Principal: principal, RequestID: "history_delete_1", Collection: "records", ID: id,
		IfMatch: EntityTagSet{Present: true, Values: []string{updated.Record.ETag}}}); err != nil {
		t.Fatal(err)
	}

	// The record is gone; its history is not.
	page, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: id.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || page.NextBefore != 0 {
		t.Fatalf("history = %+v", page)
	}
	operations := []string{page.Items[0].Operation, page.Items[1].Operation, page.Items[2].Operation}
	if !slices.Equal(operations, []string{"delete", "update", "create"}) {
		t.Fatalf("operations = %v", operations)
	}
	update := page.Items[1]
	slices.Sort(update.ChangedFields)
	if update.Version != 2 || update.PreviousVersion == nil || *update.PreviousVersion != 1 ||
		!slices.Equal(update.ChangedFields, []string{"count", "title"}) || update.RequestID != "history_update_1" {
		t.Fatalf("update entry = %+v", update)
	}
	for _, entry := range page.Items {
		if entry.Actor.Kind != "administrator" || entry.Actor.ID != principal.ID.String() || entry.Actor.Name != "recordops@example.test" ||
			entry.CommittedAt.IsZero() || entry.CommittedAt.Location() != time.UTC || entry.ChangedFields == nil {
			t.Fatalf("entry = %+v", entry)
		}
	}
	if page.Items[2].PreviousVersion != nil || page.Items[0].Version != 3 {
		t.Fatalf("version chain = %+v", page.Items)
	}

	// Pages continue strictly below the last version shown.
	first, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: id.String(), Limit: 2})
	if err != nil || len(first.Items) != 2 || first.NextBefore != 2 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: id.String(), Limit: 2, Before: first.NextBefore})
	if err != nil || len(second.Items) != 1 || second.Items[0].Operation != "create" || second.NextBefore != 0 {
		t.Fatalf("second page = %+v, %v", second, err)
	}

	// A service token actor is named by its token; a removed actor keeps its ID.
	tokenID, other := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.service_tokens(id,name,token_hash,active,expires_at,created_at)
 values($1,'nightly-import',decode(repeat('cc',32),'hex'),true,now()+interval '1 day',now())`, tokenID); err != nil {
		t.Fatal(err)
	}
	var collectionID uuid.UUID
	if err := pool.QueryRow(ctx, `select collection_id from pgbase_meta.record_audit_events where record_id=$1 limit 1`, id).Scan(&collectionID); err != nil {
		t.Fatal(err)
	}
	for version, actor := range []uuid.UUID{tokenID, uuid.New()} {
		operation, previous, etag, compatibility, fields := "create", "NULL", "NULL", "missing-idempotency-key", "ARRAY['title']"
		if version == 1 {
			operation, previous, etag, compatibility = "update", "1", "'etag-1'", "none"
		}
		if _, err := pool.Exec(ctx, `insert into pgbase_meta.record_audit_events(event_id,actor_kind,actor_id,request_id,collection_id,collection_name,
 record_id,operation,schema_version,schema_digest,previous_version,new_version,previous_etag,new_etag,changed_fields,input_hash,compatibility,committed_at)
 values(gen_random_uuid(),'service',$1,'history_service',$2,'records',$3,$4,1,decode(repeat('aa',32),'hex'),`+previous+`,$5,`+etag+`,'etag-x',`+fields+`,
 decode(repeat('bb',32),'hex'),$6,now())`, actor, collectionID, other, operation, version+1, compatibility); err != nil {
			t.Fatal(err)
		}
	}
	service, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: other.String()})
	if err != nil || len(service.Items) != 2 {
		t.Fatalf("service history = %+v, %v", service, err)
	}
	if service.Items[1].Actor.Kind != "service" || service.Items[1].Actor.Name != "nightly-import" || service.Items[0].Actor.Name != "" || service.Items[0].Actor.ID == "" {
		t.Fatalf("service actors = %+v", service.Items)
	}

	// Unknown IDs read as empty; only administrators may read history.
	if empty, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: uuid.NewString()}); err != nil || len(empty.Items) != 0 {
		t.Fatalf("unknown record history = %+v, %v", empty, err)
	}
	user := Principal{Kind: identity.User, ID: uuid.New()}
	if _, err := records.History(ctx, HistoryRequest{Principal: user, RequestID: testRequestID, Collection: "records", PublicID: id.String()}); !errors.Is(err, recordaccess.ErrDenied) {
		t.Fatalf("user history error = %v", err)
	}
	if _, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "missing", PublicID: id.String()}); !errors.Is(err, query.ErrCollectionNotFound) {
		t.Fatalf("missing collection error = %v", err)
	}
	var invalid *Error
	if _, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: "not-a-uuid"}); !errors.As(err, &invalid) || invalid.Code != CodeInvalidRecordID {
		t.Fatalf("invalid id error = %v", err)
	}
	if _, err := records.History(ctx, HistoryRequest{Principal: principal, RequestID: testRequestID, Collection: "records", PublicID: id.String(), Limit: MaximumHistoryLimit + 1}); !errors.As(err, &invalid) || invalid.Code != CodeInvalidRequest {
		t.Fatalf("oversized limit error = %v", err)
	}
}
