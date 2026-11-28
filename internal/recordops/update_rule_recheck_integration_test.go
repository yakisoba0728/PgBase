//go:build integration

package recordops

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// A set_null delete is authorized against each survivor's update rule on the
// row as it was before the delete. Re-judging the survivor after its relation
// was cleared would deny every rule that traverses that relation, so a user
// could never delete the target they own.
func TestSetNullDeleteChecksSurvivorUpdateRuleOnlyBeforeClearing(t *testing.T) {
	f := newUserAccessFixture(t)
	ctx := recordOperationsTestContext(t)
	apply := func(input schema.CreateCollectionInput) {
		t.Helper()
		plan, err := f.schemas.Preview(ctx, schema.NewCreateChange(input))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.schemas.Apply(ctx, schema.LegacyApply(schema.NewCreateChange(input), plan, f.admin.ID)); err != nil {
			t.Fatal(err)
		}
	}
	apply(schema.CreateCollectionInput{Name: "rc_projects", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText}}})
	apply(schema.CreateCollectionInput{Name: "rc_tasks", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText},
		{Name: "project", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rc_projects", Cardinality: schema.RelationSingle, OnDelete: schema.RelationSetNull}},
	}})
	f.enable(t, "rc_projects")
	f.enable(t, "rc_tasks")
	allow := accessrule.Rule{Op: "allow"}
	throughProject, err := query.ParseAccessRule("project.name ?= 'mine'")
	if err != nil {
		t.Fatal(err)
	}
	rules := recordaccess.NewRuleService(f.pool, f.schemas)
	if _, err := rules.Set(ctx, "rc_projects", accessrule.Rules{List: allow, View: allow, Create: allow, Update: allow, Delete: allow}); err != nil {
		t.Fatal(err)
	}
	if _, err := rules.Set(ctx, "rc_tasks", accessrule.Rules{List: allow, View: allow, Create: allow, Update: throughProject, Delete: allow}); err != nil {
		t.Fatal(err)
	}
	create := func(collection string, input map[string]json.RawMessage) uuid.UUID {
		t.Helper()
		result, err := f.records.Create(ctx, CreateRequest{Principal: f.admin, RequestID: "rule-recheck-" + uuid.NewString(), Collection: collection, Input: input})
		if err != nil {
			t.Fatal(err)
		}
		return uuid.MustParse(result.Record.Data["id"].(string))
	}

	mine := create("rc_projects", map[string]json.RawMessage{"name": json.RawMessage(`"mine"`)})
	task := create("rc_tasks", map[string]json.RawMessage{"title": json.RawMessage(`"t"`), "project": relationUUIDJSON(mine)})
	requestID := "rule-recheck-delete-mine"
	if _, err := f.records.Delete(ctx, DeleteRequest{Principal: f.first, RequestID: requestID, Collection: "rc_projects", ID: mine}); err != nil {
		t.Fatalf("user delete of a set_null target whose survivor rule traverses the cleared relation = %v", err)
	}
	got, err := f.records.Get(ctx, GetRequest{Principal: f.admin, RequestID: "rule-recheck-get", Collection: "rc_tasks", ID: task})
	if err != nil {
		t.Fatal(err)
	}
	if got.Data["project"] != nil || got.Version != 2 {
		t.Fatalf("survivor after delete = %#v version %d, want a cleared relation at version 2", got.Data["project"], got.Version)
	}
	var derived int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM pgbase_meta.record_audit_events WHERE record_id = $1 AND request_id = $2 AND operation = 'update'`, task, requestID).Scan(&derived); err != nil {
		t.Fatal(err)
	}
	if derived != 1 {
		t.Fatalf("derived survivor update audit events = %d, want 1", derived)
	}

	// The pre-image check still applies: a survivor the caller may not update
	// keeps the whole delete from happening.
	other := create("rc_projects", map[string]json.RawMessage{"name": json.RawMessage(`"other"`)})
	foreign := create("rc_tasks", map[string]json.RawMessage{"title": json.RawMessage(`"f"`), "project": relationUUIDJSON(other)})
	if _, err := f.records.Delete(ctx, DeleteRequest{Principal: f.first, RequestID: "rule-recheck-delete-other", Collection: "rc_projects", ID: other}); !errors.Is(err, query.ErrRecordNotFound) {
		t.Fatalf("delete with an unauthorized survivor = %v, want not found", err)
	}
	got, err = f.records.Get(ctx, GetRequest{Principal: f.admin, RequestID: "rule-recheck-get-foreign", Collection: "rc_tasks", ID: foreign})
	if err != nil {
		t.Fatal(err)
	}
	if got.Data["project"] != other.String() || got.Version != 1 {
		t.Fatalf("survivor after denied delete = %#v version %d, want untouched", got.Data["project"], got.Version)
	}

	// A direct PATCH keeps its documented post-write check: the update rule must
	// also hold for the row the write produced.
	third := create("rc_projects", map[string]json.RawMessage{"name": json.RawMessage(`"mine"`)})
	moved := create("rc_tasks", map[string]json.RawMessage{"title": json.RawMessage(`"m"`), "project": relationUUIDJSON(third)})
	_, err = f.records.Update(ctx, UpdateRequest{Principal: f.first, RequestID: "rule-recheck-patch", Collection: "rc_tasks", ID: moved, Input: map[string]json.RawMessage{"project": json.RawMessage(`null`)}})
	if !errors.Is(err, recordaccess.ErrDenied) {
		t.Fatalf("PATCH that leaves the update rule = %v, want access denied", err)
	}
}
