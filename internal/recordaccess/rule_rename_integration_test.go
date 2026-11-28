//go:build integration

package recordaccess_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

type ruleRenameFixture struct {
	t       *testing.T
	ctx     context.Context
	schemas *schema.Service
	rules   *recordaccess.RuleService
	actor   uuid.UUID
}

func newRuleRenameFixture(t *testing.T) *ruleRenameFixture {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	actor := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO pgbase_meta.admins(id,email,password_hash,active,created_at,updated_at) VALUES($1,'rule-rename@example.test','x',true,now(),now())`, actor); err != nil {
		t.Fatal(err)
	}
	schemas := schema.NewService(pool, nil, nil)
	schemas.SetRuleSourceRewriter(query.RewriteAccessRuleSource)
	return &ruleRenameFixture{t: t, ctx: ctx, schemas: schemas, rules: recordaccess.NewRuleService(pool, schemas), actor: actor}
}

func (f *ruleRenameFixture) apply(change schema.Change) error {
	plan, err := f.schemas.Preview(f.ctx, change)
	if err != nil {
		return err
	}
	_, err = f.schemas.Apply(f.ctx, schema.LegacyApply(change, plan, f.actor))
	return err
}

func (f *ruleRenameFixture) create(input schema.CreateCollectionInput) {
	if err := f.apply(schema.NewCreateChange(input)); err != nil {
		f.t.Fatalf("create %s: %v", input.Name, err)
	}
}

// setExpressions stores expression rules the way the admin API does.
func (f *ruleRenameFixture) setExpressions(collection string, list, view string) {
	raw, _ := json.Marshal(map[string]any{
		"list": map[string]any{"op": "expression", "expression": list}, "view": map[string]any{"op": "expression", "expression": view},
		"create": map[string]any{"op": "deny"}, "update": map[string]any{"op": "deny"}, "delete": map[string]any{"op": "deny"},
	})
	rules, err := query.ParseAccessRules(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.rules.Set(f.ctx, collection, rules); err != nil {
		f.t.Fatalf("set %s rules: %v", collection, err)
	}
}

// stored returns a collection's stored rules after checking that they still
// compile against the current catalog and that their expression text, edited
// and saved again as the admin UI does, parses to a policy that compiles too.
func (f *ruleRenameFixture) stored(collection string) accessrule.Rules {
	policy, err := f.rules.Get(f.ctx, collection)
	if err != nil {
		f.t.Fatal(err)
	}
	catalog, err := f.schemas.Catalog(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := recordaccess.ValidateRules(catalog, catalog.Collections[collection], policy.Rules); err != nil {
		f.t.Fatalf("%s stored rules no longer compile: %v", collection, err)
	}
	sources := policy.Rules.PocketBase()
	raw, _ := json.Marshal(map[string]any{
		"list": map[string]any{"op": "expression", "expression": *sources.List}, "view": map[string]any{"op": "expression", "expression": *sources.View},
		"create": map[string]any{"op": "deny"}, "update": map[string]any{"op": "deny"}, "delete": map[string]any{"op": "deny"},
	})
	reparsed, err := query.ParseAccessRules(raw)
	if err == nil {
		err = recordaccess.ValidateRules(catalog, catalog.Collections[collection], reparsed)
	}
	if err != nil {
		f.t.Fatalf("%s stored expression text no longer saves: %v", collection, err)
	}
	return policy.Rules
}

func TestCollectionRenameRewritesStoredRuleExpressions(t *testing.T) {
	f := newRuleRenameFixture(t)
	f.create(schema.CreateCollectionInput{Name: "rr_members", Fields: []schema.FieldInput{{Name: "user", Type: schema.TypeUUID}}})
	f.create(schema.CreateCollectionInput{Name: "rr_teams", Fields: []schema.FieldInput{{Name: "title", Type: schema.TypeText}}})
	f.setExpressions("rr_teams",
		"@collection.rr_members.user ?= @request.auth.id && title != '@collection.rr_members.user'",
		`@collection.rr_members.user ?= @request.auth.id || title = "@collection.rr_members.x"`)
	catalog, err := f.schemas.Catalog(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	members := catalog.Collections["rr_members"].ID
	if err := f.apply(schema.NewUpdateChange(schema.UpdateCollectionInput{Name: "rr_team_members", CollectionID: &members})); err != nil {
		t.Fatal(err)
	}
	rules := f.stored("rr_teams")
	if got := *rules.List.Expression; got != "@collection.rr_team_members.user ?= @request.auth.id && title != '@collection.rr_members.user'" {
		t.Fatalf("list expression after rename = %q", got)
	}
	if got := *rules.PocketBase().View; got != `@collection.rr_team_members.user ?= @request.auth.id || title = "@collection.rr_members.x"` {
		t.Fatalf("pocketbase view rule after rename = %q", got)
	}
}
