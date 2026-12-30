package realtime

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestReplayValidatesSubscriptionBeforeSkippingIdleOrExpiredCursor(t *testing.T) {
	collection := schema.Collection{ID: uuid.New(), Name: "orders"}
	principal := identity.Subject{Kind: identity.User, ID: uuid.New()}
	r := replaySnapshot{
		floor: 3, head: 10,
		catalog:  schema.Catalog{Collections: map[string]schema.Collection{collection.Name: collection}},
		admitted: map[replayAdmissionKey]bool{{collection: collection.ID, principal: principal}: true},
		rules:    map[uuid.UUID]replayRules{collection.ID: {}},
	}
	expired, ahead := r.floor-1, r.head+1
	for _, tc := range []struct {
		after *int64
		want  error
	}{{nil, nil}, {&r.head, nil}, {&expired, ErrCursorExpired}, {&ahead, ErrCursorInvalid}} {
		req := ReadRequest{Principal: principal, Collection: collection.Name, After: tc.after, Fields: "absent"}
		var invalid *query.ValidationError
		if _, _, err := r.read(t.Context(), req); !errors.As(err, &invalid) {
			t.Fatalf("expected projection error before cursor check, got %v", err)
		}
		req.Fields = ""
		events, cursor, err := r.read(t.Context(), req)
		if !errors.Is(err, tc.want) {
			t.Fatalf("cursor error = %v, want %v", err, tc.want)
		}
		if tc.want == nil && (cursor != r.head || events == nil || len(events) != 0) {
			t.Fatalf("idle read = %#v, cursor %d", events, cursor)
		}
	}
	if cursor, read, err := r.replayCursor(&r.floor); err != nil || !read || cursor != r.floor {
		t.Fatalf("read at retained boundary = %d, %t, %v", cursor, read, err)
	}
}

func TestReplayBindsOwnerAndBothRecordIdentitiesAfterCursor(t *testing.T) {
	collection := schema.Collection{ID: uuid.New(), Name: "orders"}
	owner, record := uuid.New(), uuid.New()
	request := ReadRequest{Principal: identity.Subject{Kind: identity.User, ID: owner}, PublicID: "original"}
	r := replaySnapshot{
		rules:     map[uuid.UUID]replayRules{collection.ID: {}},
		recordIDs: map[replayRecordKey]uuid.UUID{{collection: collection.ID, public: request.PublicID}: record},
	}
	plan, err := r.prepareEventQuery(t.Context(), request, collection)
	if err != nil {
		t.Fatal(err)
	}
	for _, cursor := range []int64{0, 15} {
		statement, args := plan.statement(cursor)
		if !slices.Equal(args, []any{collection.ID, cursor, owner, request.PublicID, record}) {
			t.Fatalf("bound arguments = %#v", args)
		}
		for _, part := range []string{"event.owner_user_id=$3", "->>'id'=$4", "event.record_id=$5"} {
			if !strings.Contains(statement, part) {
				t.Fatalf("missing %q in %s", part, statement)
			}
		}
		if strings.Contains(statement, "jsonb_populate_record") {
			t.Fatal("owner-only replay joined a record")
		}
	}
}

func TestReplayUsesCommittedPublicIdentityAndNumberPrecision(t *testing.T) {
	collection := schema.Collection{Fields: []schema.Field{{Name: "total", ColumnName: "amount", Type: schema.TypeNumeric}}}
	r := replaySnapshot{}
	item := pendingEvent{
		event:        Event{Operation: "update"},
		snapshot:     []byte("{\"id\":\"internal\"}"),
		publicRecord: []byte("{\"id\":\"committed\",\"amount\":9007199254740993}"),
	}
	event, err := r.projectEvent(t.Context(), collection, item)
	if err != nil || event.PublicID != "committed" || event.Record["id"] != event.PublicID || event.Action != "update" || event.Record["total"] != json.Number("9007199254740993") {
		t.Fatalf("projected event = %+v, err = %v", event, err)
	}
	item.publicRecord = []byte("{}")
	if _, err := r.projectEvent(t.Context(), collection, item); err == nil {
		t.Fatal("missing public identity was accepted")
	}
}
