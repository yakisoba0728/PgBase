//go:build integration

package realtime

import (
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

// A record rule that passes for the current row must not replay an earlier
// version that failed it: the payload is that earlier snapshot, which no list
// or view request could ever have returned.
func TestReplayRequiresTheRuleToPassForTheEventSnapshot(t *testing.T) {
	ctx := t.Context()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := migrate.New(pool, logger).Up(ctx); err != nil {
		t.Fatal(err)
	}
	administrator := uuid.New()
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.admins(id,email,password_hash,active,created_at,updated_at)
		values($1,'snapshot-admin@example.test','test',true,current_timestamp,current_timestamp)`, administrator); err != nil {
		t.Fatal(err)
	}
	schemas := schema.NewService(pool, &schema.Cache{}, nil)
	for _, input := range []schema.CreateCollectionInput{
		{Name: "snapshot_people", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText, Required: true}}},
		{Name: "snapshot_posts", Fields: []schema.FieldInput{
			{Name: "status", Type: schema.TypeText, Required: true},
			{Name: "body", Type: schema.TypeText},
			{Name: "owner", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "snapshot_people", Cardinality: schema.RelationSingle, OnDelete: schema.RelationRestrict}},
		}},
	} {
		change := schema.NewCreateChange(input)
		plan, err := schemas.Preview(ctx, change)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := schemas.Apply(ctx, schema.LegacyApply(change, plan, administrator)); err != nil {
			t.Fatal(err)
		}
		if _, err := recordaccess.NewService(pool).Set(ctx, input.Name, true); err != nil {
			t.Fatal(err)
		}
	}
	records := recordops.NewService(pool, schemas, []byte("0123456789abcdef0123456789abcdef"), nil, nil, nil)
	admin := identity.Subject{Kind: identity.Administrator, ID: administrator}
	raw := func(value any) json.RawMessage {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	create := func(collection string, input map[string]json.RawMessage) string {
		t.Helper()
		created, err := records.Create(ctx, recordops.CreateRequest{Principal: admin, RequestID: uuid.NewString(), Collection: collection, Input: input})
		if err != nil {
			t.Fatal(err)
		}
		return created.Record.Data["id"].(string)
	}
	update := func(id string, input map[string]json.RawMessage) {
		t.Helper()
		if _, err := records.Update(ctx, recordops.UpdateRequest{Principal: admin, RequestID: uuid.NewString(), Collection: "snapshot_posts", PublicID: id, Input: input}); err != nil {
			t.Fatal(err)
		}
	}
	ada := create("snapshot_people", map[string]json.RawMessage{"name": raw("Ada")})
	bob := create("snapshot_people", map[string]json.RawMessage{"name": raw("Bob")})
	// A draft with private text, then published with new text.
	published := create("snapshot_posts", map[string]json.RawMessage{"status": raw("draft"), "body": raw("internal salary numbers"), "owner": raw(ada)})
	update(published, map[string]json.RawMessage{"status": raw("published"), "body": raw("announcement")})
	// Owned by Bob, then handed to Ada.
	transferred := create("snapshot_posts", map[string]json.RawMessage{"status": raw("published"), "body": raw("bob's notes"), "owner": raw(bob)})
	update(transferred, map[string]json.RawMessage{"owner": raw(ada), "body": raw("ada's notes")})

	service := NewService(pool, logger, schemas)
	// One pass publishes one version of each record.
	for range 2 {
		if err := service.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rules := recordaccess.NewRuleService(pool, schemas)
	allow := accessrule.Rule{Op: "allow"}
	guest := identity.Subject{Kind: identity.Anonymous}
	for _, tc := range []struct {
		name   string
		rule   string
		record string
		bodies []string
	}{
		{"draft then published", "status = 'published'", published, []string{"announcement"}},
		{"published throughout", "status = 'published'", transferred, []string{"bob's notes", "ada's notes"}},
		// The single relation is checked against the event's own target, not
		// the one the row points at today.
		{"relation transferred", "owner.name = 'Ada'", transferred, []string{"ada's notes"}},
		{"relation unchanged", "owner.name = 'Ada'", published, []string{"internal salary numbers", "announcement"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule, err := query.ParseAccessRule(tc.rule)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rules.Set(ctx, "snapshot_posts", accessrule.Rules{List: rule, View: rule, Create: allow, Update: allow, Delete: allow}); err != nil {
				t.Fatal(err)
			}
			zero := int64(0)
			events, _, err := service.ReadFor(ctx, ReadRequest{Principal: guest, Collection: "snapshot_posts", PublicID: tc.record, After: &zero})
			if err != nil {
				t.Fatal(err)
			}
			bodies := make([]string, 0, len(events))
			for _, event := range events {
				body, _ := event.Record["body"].(string)
				bodies = append(bodies, body)
			}
			if !slices.Equal(bodies, tc.bodies) {
				t.Fatalf("replayed %q, want %q", bodies, tc.bodies)
			}
		})
	}
}
