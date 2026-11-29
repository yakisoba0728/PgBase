//go:build integration

package recordaccess_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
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

// updateFields applies one designer update of collection's fields: edit may
// rename a field and returns false to drop it.
func (f *ruleRenameFixture) updateFields(collection string, edit func(*schema.FieldInput) bool) (schema.Plan, schema.Change, error) {
	catalog, err := f.schemas.Catalog(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	inputs := []schema.FieldInput{}
	for _, field := range catalog.Collections[collection].Fields {
		id, system := field.ID, field.System
		input := schema.FieldInput{ID: &id, Name: field.Name, Type: field.Type, Required: field.Required, Unique: field.Unique, Indexed: field.Indexed, Hidden: field.Hidden, System: &system}
		if field.Relation != nil {
			for _, target := range catalog.Collections {
				if target.ID == field.Relation.TargetCollectionID {
					input.Relation = &schema.RelationInput{TargetCollection: target.Name, Cardinality: field.Relation.Cardinality, OnDelete: field.Relation.OnDelete}
				}
			}
		}
		if edit(&input) {
			inputs = append(inputs, input)
		}
	}
	change := schema.NewUpdateChange(schema.UpdateCollectionInput{Name: collection, Fields: inputs})
	plan, err := f.schemas.Preview(f.ctx, change)
	return plan, change, err
}

func (f *ruleRenameFixture) rename(collection string, names map[string]string) {
	plan, change, err := f.updateFields(collection, func(field *schema.FieldInput) bool {
		if name, ok := names[field.Name]; ok {
			field.Name = name
		}
		return true
	})
	if err == nil {
		_, err = f.schemas.Apply(f.ctx, schema.LegacyApply(change, plan, f.actor))
	}
	if err != nil {
		f.t.Fatalf("rename %s fields %v: %v", collection, names, err)
	}
}

func TestFieldRenameRewritesEveryRuleThatReachesTheField(t *testing.T) {
	f := newRuleRenameFixture(t)
	f.create(schema.CreateCollectionInput{Name: "rr_people", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText}, {Name: "verified", Type: schema.TypeBoolean}, {Name: "nickname", Type: schema.TypeText}}})
	f.create(schema.CreateCollectionInput{Name: "rr_posts", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText}, {Name: "meta", Type: schema.TypeJSONB},
		{Name: "author", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rr_people", Cardinality: schema.RelationSingle, OnDelete: schema.RelationRestrict}},
	}})
	f.create(schema.CreateCollectionInput{Name: "rr_comments", Fields: []schema.FieldInput{
		{Name: "body", Type: schema.TypeText},
		{Name: "post", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rr_posts", Cardinality: schema.RelationSingle, OnDelete: schema.RelationCascade}},
	}})
	f.setExpressions("rr_posts",
		"title:lower = 'title' && author.verified = true && meta.title = 'x'",
		"title = @request.body.title || rr_comments_via_post.body ?= title")
	f.setExpressions("rr_people",
		"@collection.rr_posts.title ?= 'title' && name:length > 0",
		"rr_posts_via_author.title ?= name")
	f.setExpressions("rr_comments",
		"post.title != '' && post.author.name = 'a'",
		"post.author.verified = true && body = post.title")

	f.rename("rr_posts", map[string]string{"title": "headline", "author": "writer"})
	f.rename("rr_people", map[string]string{"name": "display_name"})

	for collection, want := range map[string][2]string{
		"rr_posts":    {"headline:lower = 'title' && writer.verified = true && meta.title = 'x'", "headline = @request.body.headline || rr_comments_via_post.body ?= headline"},
		"rr_people":   {"@collection.rr_posts.headline ?= 'title' && display_name:length > 0", "rr_posts_via_writer.headline ?= display_name"},
		"rr_comments": {"post.headline != '' && post.writer.display_name = 'a'", "post.writer.verified = true && body = post.headline"},
	} {
		rules := f.stored(collection)
		if got := [2]string{*rules.List.Expression, *rules.View.Expression}; got != want {
			t.Errorf("%s expressions after renames =\n %q\nwant\n %q", collection, got, want)
		}
	}
}

func TestFieldDropRefusedWhileARuleReadsIt(t *testing.T) {
	f := newRuleRenameFixture(t)
	f.create(schema.CreateCollectionInput{Name: "rd_people", Fields: []schema.FieldInput{{Name: "verified", Type: schema.TypeBoolean}, {Name: "nickname", Type: schema.TypeText}}})
	f.create(schema.CreateCollectionInput{Name: "rd_posts", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText},
		{Name: "author", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rd_people", Cardinality: schema.RelationSingle, OnDelete: schema.RelationRestrict}},
	}})
	f.setExpressions("rd_posts", "author.verified = true", "title != ''")
	drop := func(name string) func(*schema.FieldInput) bool {
		return func(field *schema.FieldInput) bool { return field.Name != name }
	}
	details := func(err error) []schema.ValidationDetail {
		var invalid *schema.ValidationError
		if !errors.As(err, &invalid) {
			t.Fatalf("drop error = %v", err)
		}
		return invalid.Details
	}
	want := []schema.ValidationDetail{{Field: "collections.rd_posts.rules.list", Code: "rule_references_field"}}
	if _, _, err := f.updateFields("rd_people", drop("verified")); !reflect.DeepEqual(details(err), want) {
		t.Fatalf("plan drop of a rule-read field = %v", err)
	}

	// A rule that starts reading the field after the plan is still caught at apply.
	plan, change, err := f.updateFields("rd_people", drop("nickname"))
	if err != nil {
		t.Fatal(err)
	}
	f.setExpressions("rd_posts", "author.verified = true", "author.nickname = 'x'")
	want = []schema.ValidationDetail{{Field: "collections.rd_posts.rules.view", Code: "rule_references_field"}}
	if _, err := f.schemas.Apply(f.ctx, schema.LegacyApply(change, plan, f.actor)); !reflect.DeepEqual(details(err), want) {
		t.Fatalf("apply drop of a rule-read field = %v", err)
	}
	catalog, err := f.schemas.Catalog(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Collections["rd_people"].Fields) != 2 {
		t.Fatalf("refused drop removed a field: %+v", catalog.Collections["rd_people"].Fields)
	}

	// Once no rule reads it, the field drops as before.
	f.setExpressions("rd_posts", "title != ''", "title != ''")
	plan, change, err = f.updateFields("rd_people", drop("verified"))
	if err == nil {
		_, err = f.schemas.Apply(f.ctx, schema.LegacyApply(change, plan, f.actor))
	}
	if err != nil {
		t.Fatal(err)
	}
}
