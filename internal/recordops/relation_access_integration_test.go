//go:build integration

package recordops

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Relations do not block public access (docs/user-access.md once said so);
// instead every relation path is checked against the target's own view rule.
// Each assertion below would observe the hidden target if that check leaked.
func TestPublicRelationPathsNeverRevealHiddenTargets(t *testing.T) {
	f := newUserAccessFixture(t)
	ctx := recordOperationsTestContext(t)
	apply := func(input schema.CreateCollectionInput) {
		plan, err := f.schemas.Preview(ctx, schema.NewCreateChange(input))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.schemas.Apply(ctx, schema.LegacyApply(schema.NewCreateChange(input), plan, f.admin.ID)); err != nil {
			t.Fatal(err)
		}
	}
	maximum := 4
	apply(schema.CreateCollectionInput{Name: "rel_targets", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText, Indexed: true}}})
	apply(schema.CreateCollectionInput{Name: "rel_sources", Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText},
		{Name: "target", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rel_targets", Cardinality: schema.RelationSingle, OnDelete: schema.RelationSetNull}},
		{Name: "tags", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "rel_targets", Cardinality: schema.RelationMultiple, MaxSelect: &maximum}},
	}})
	f.enable(t, "rel_targets")
	f.enable(t, "rel_sources")
	allow := accessrule.Rule{Op: "allow"}
	visibleTarget := accessrule.Rule{Op: "eq", Field: "name", Value: json.RawMessage(`"visible"`)}
	visibleSource := accessrule.Rule{Op: "ne", Field: "name", Value: json.RawMessage(`"hidden-source"`)}
	rules := recordaccess.NewRuleService(f.pool, f.schemas)
	if _, err := rules.Set(ctx, "rel_targets", accessrule.Rules{List: visibleTarget, View: visibleTarget, Create: allow, Update: allow, Delete: allow}); err != nil {
		t.Fatal(err)
	}
	if _, err := rules.Set(ctx, "rel_sources", accessrule.Rules{List: visibleSource, View: visibleSource, Create: allow, Update: allow, Delete: allow}); err != nil {
		t.Fatal(err)
	}
	create := func(principal Principal, collection, body string) (string, error) {
		var input map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			t.Fatal(err)
		}
		result, err := f.records.Create(ctx, CreateRequest{Principal: principal, RequestID: "relation-" + uuid.NewString(), Collection: collection, Input: input})
		if err != nil {
			return "", err
		}
		return result.Record.Data["id"].(string), nil
	}
	must := func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	visible := must(create(f.admin, "rel_targets", `{"name":"visible"}`))
	hidden := must(create(f.admin, "rel_targets", `{"name":"secret"}`))
	must(create(f.admin, "rel_sources", fmt.Sprintf(`{"name":"s1","target":%q,"tags":[%q,%q]}`, hidden, visible, hidden)))
	s2 := must(create(f.admin, "rel_sources", fmt.Sprintf(`{"name":"s2","target":%q}`, visible)))
	must(create(f.admin, "rel_sources", fmt.Sprintf(`{"name":"hidden-source","target":%q}`, hidden)))

	for _, principal := range []Principal{{Kind: identity.Anonymous}, f.first} {
		list := func(collection, filter, sort, expand string) []map[string]any {
			t.Helper()
			page, err := f.records.List(ctx, ListRequest{Principal: principal, RequestID: "relation-list-" + uuid.NewString(), Collection: collection, Limit: 50, Filter: filter, Sort: sort, Expand: expand})
			if err != nil {
				t.Fatalf("%v list %s filter=%q sort=%q expand=%q: %v", principal.Kind, collection, filter, sort, expand, err)
			}
			return page.Items
		}
		names := func(items []map[string]any) []string {
			result := []string{}
			for _, item := range items {
				result = append(result, item["name"].(string))
			}
			return result
		}
		// Raw single and multiple relation IDs.
		for _, item := range list("rel_sources", "", "", "") {
			switch item["name"] {
			case "s1":
				if item["target"] != nil || fmt.Sprint(item["tags"]) != fmt.Sprint([]any{visible}) {
					t.Fatalf("%v s1 relation ids = %v / %v", principal.Kind, item["target"], item["tags"])
				}
			case "hidden-source":
				t.Fatalf("%v listed a source hidden by its own rule", principal.Kind)
			}
		}
		// Filters through a relation path must not act as an existence oracle.
		for _, filter := range []string{"target.name = 'secret'", "tags.name = 'secret'", "target.name ~ 'sec'"} {
			if got := names(list("rel_sources", filter, "", "")); len(got) != 0 {
				t.Fatalf("%v filter %q matched %v through a hidden target", principal.Kind, filter, got)
			}
		}
		if got := names(list("rel_sources", "target.name = 'visible'", "", "")); !slices.Equal(got, []string{"s2"}) {
			t.Fatalf("%v visible filter = %v", principal.Kind, got)
		}
		// A hidden target sorts as an absent value (nulls last), never by its name.
		if got := names(list("rel_sources", "", "target.name", "")); !slices.Equal(got, []string{"s2", "s1"}) {
			t.Fatalf("%v sort by hidden target = %v", principal.Kind, got)
		}
		for _, item := range list("rel_sources", "", "", "target,tags") {
			expanded, _ := json.Marshal(item["expand"])
			if strings.Contains(string(expanded), "secret") {
				t.Fatalf("%v expand revealed the hidden target: %s", principal.Kind, expanded)
			}
		}
		// Reverse paths apply the source's own rule.
		if got := names(list("rel_targets", "rel_sources_via_target.name = 'hidden-source'", "", "")); len(got) != 0 {
			t.Fatalf("%v reverse filter matched %v through a hidden source", principal.Kind, got)
		}
		// Writes cannot point at a hidden target, and the refusal is the one a
		// missing target gets, so a write is no existence oracle.
		missing := uuid.New().String()
		for _, id := range []string{hidden, missing} {
			_, err := create(principal, "rel_sources", fmt.Sprintf(`{"name":"probe","tags":[%q]}`, id))
			assertQueryValidation(t, err, "tags", "relation_target_invalid")
			_, err = create(principal, "rel_sources", fmt.Sprintf(`{"name":"probe","target":%q}`, id))
			assertQueryValidation(t, err, "target", "relation_target_invalid")
			_, err = f.records.Update(ctx, UpdateRequest{Principal: principal, RequestID: "relation-update-" + uuid.NewString(), Collection: "rel_sources", ID: uuid.MustParse(s2), Input: map[string]json.RawMessage{"target": json.RawMessage(fmt.Sprintf("%q", id))}})
			assertQueryValidation(t, err, "target", "relation_target_invalid")
			_, err = f.records.Update(ctx, UpdateRequest{Principal: principal, RequestID: "relation-update-" + uuid.NewString(), Collection: "rel_sources", ID: uuid.MustParse(s2), Input: map[string]json.RawMessage{"tags+": json.RawMessage(fmt.Sprintf("[%q]", id))}})
			assertQueryValidation(t, err, "tags", "relation_target_invalid")
		}
		// With a missing target in a later field, the earlier field is named
		// whether its own target is hidden or missing, exactly as Lock names
		// the first field with a missing target.
		for _, id := range []string{hidden, missing} {
			_, err := create(principal, "rel_sources", fmt.Sprintf(`{"name":"probe","target":%q,"tags":[%q]}`, id, uuid.NewString()))
			assertQueryValidation(t, err, "target", "relation_target_invalid")
		}
		_, err := create(principal, "rel_sources", fmt.Sprintf(`{"name":"probe","target":%q,"tags":[%q]}`, visible, hidden))
		assertQueryValidation(t, err, "tags", "relation_target_invalid")
	}
	// A target collection the caller cannot use at all answers the same way.
	if _, err := recordaccess.NewService(f.pool).Set(ctx, "rel_targets", false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{visible, uuid.NewString()} {
		_, err := create(f.first, "rel_sources", fmt.Sprintf(`{"name":"probe","target":%q}`, id))
		assertQueryValidation(t, err, "target", "relation_target_invalid")
	}
}

// Text record IDs are chosen by clients (slugs, emails, usernames), so a write
// must not tell a text target hidden by its view rule from one no record holds.
// Both answer relation_target_invalid on the first relation field, in field
// order, whose target is missing or hidden, exactly as UUID targets do.
func TestPublicRelationWritesTreatHiddenAndMissingTextTargetsAlike(t *testing.T) {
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
	maximum := 4
	apply(schema.CreateCollectionInput{
		Name:     "slug_targets",
		RecordID: &schema.RecordIDPolicy{Kind: schema.RecordIDText, MinLength: 1, MaxLength: 64, Pattern: `^[a-z0-9-]+$`},
		Fields:   []schema.FieldInput{{Name: "name", Type: schema.TypeText}},
	})
	apply(schema.CreateCollectionInput{Name: "uuid_targets", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText}}})
	apply(schema.CreateCollectionInput{Name: "slug_sources", Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText},
		{Name: "early", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "uuid_targets", Cardinality: schema.RelationSingle}},
		{Name: "target", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "slug_targets", Cardinality: schema.RelationSingle}},
		{Name: "tags", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "slug_targets", Cardinality: schema.RelationMultiple, MaxSelect: &maximum}},
		{Name: "late", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "uuid_targets", Cardinality: schema.RelationSingle}},
	}})
	for _, name := range []string{"slug_targets", "uuid_targets", "slug_sources"} {
		f.enable(t, name)
	}
	allow := accessrule.Rule{Op: "allow"}
	visibleOnly := accessrule.Rule{Op: "eq", Field: "name", Value: json.RawMessage(`"visible"`)}
	rules := recordaccess.NewRuleService(f.pool, f.schemas)
	for _, name := range []string{"slug_targets", "uuid_targets"} {
		if _, err := rules.Set(ctx, name, accessrule.Rules{List: visibleOnly, View: visibleOnly, Create: allow, Update: allow, Delete: allow}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rules.Set(ctx, "slug_sources", accessrule.Rules{List: allow, View: allow, Create: allow, Update: allow, Delete: allow}); err != nil {
		t.Fatal(err)
	}
	input := func(body string) map[string]json.RawMessage {
		t.Helper()
		var value map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	create := func(principal Principal, collection, body string) (string, error) {
		result, err := f.records.Create(ctx, CreateRequest{Principal: principal, RequestID: "slug-relation-" + uuid.NewString(), Collection: collection, Input: input(body)})
		if err != nil {
			return "", err
		}
		return result.Record.Data["id"].(string), nil
	}
	must := func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	must(create(f.admin, "slug_targets", `{"id":"visible-one","name":"visible"}`))
	must(create(f.admin, "slug_targets", `{"id":"alice-secret","name":"secret"}`))
	hiddenUUID := must(create(f.admin, "uuid_targets", `{"name":"secret"}`))
	source := uuid.MustParse(must(create(f.admin, "slug_sources", `{"name":"source","target":"visible-one","tags":["visible-one"]}`)))
	const hidden, missing = "alice-secret", "nobody-here"

	// Administrators keep the not-found answer for a text ID no record holds.
	if _, err := create(f.admin, "slug_sources", fmt.Sprintf(`{"name":"probe","target":%q}`, missing)); !errors.Is(err, query.ErrRecordNotFound) {
		t.Fatalf("administrator create with missing text target = %v", err)
	}

	for _, principal := range []Principal{{Kind: identity.Anonymous}, f.first} {
		update := func(body string) error {
			_, err := f.records.Update(ctx, UpdateRequest{Principal: principal, RequestID: "slug-relation-update-" + uuid.NewString(), Collection: "slug_sources", ID: source, Input: input(body)})
			return err
		}
		for _, id := range []string{hidden, missing} {
			_, err := create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","target":%q}`, id))
			assertQueryValidation(t, err, "target", "relation_target_invalid")
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","tags":["visible-one",%q]}`, id))
			assertQueryValidation(t, err, "tags", "relation_target_invalid")
			assertQueryValidation(t, update(fmt.Sprintf(`{"target":%q}`, id)), "target", "relation_target_invalid")
			assertQueryValidation(t, update(fmt.Sprintf(`{"tags+":[%q]}`, id)), "tags", "relation_target_invalid")
			assertQueryValidation(t, update(fmt.Sprintf(`{"+tags":[%q]}`, id)), "tags", "relation_target_invalid")
			// A repeated ID is a duplicate whether or not a record holds it.
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","tags":[%q,%q]}`, id, id))
			assertQueryValidation(t, err, "tags", "duplicate_relation_value")

			// The earliest field whose target is missing or hidden is named,
			// whichever kind of record ID that field's target collection uses.
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","early":%q,"target":%q}`, hiddenUUID, id))
			assertQueryValidation(t, err, "early", "relation_target_invalid")
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","early":%q,"target":%q}`, uuid.NewString(), id))
			assertQueryValidation(t, err, "early", "relation_target_invalid")
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","target":%q,"late":%q}`, id, hiddenUUID))
			assertQueryValidation(t, err, "target", "relation_target_invalid")
			_, err = create(principal, "slug_sources", fmt.Sprintf(`{"name":"probe","target":%q,"late":%q}`, id, uuid.NewString()))
			assertQueryValidation(t, err, "target", "relation_target_invalid")
			assertQueryValidation(t, update(fmt.Sprintf(`{"early":%q,"tags+":[%q]}`, hiddenUUID, id)), "early", "relation_target_invalid")
			assertQueryValidation(t, update(fmt.Sprintf(`{"tags+":[%q],"late":%q}`, id, hiddenUUID)), "tags", "relation_target_invalid")

			// Validation without a write does not look targets up, so it
			// accepts a missing text ID just as it accepts a hidden one.
			if err := f.records.Validate(ctx, ValidateRequest{Principal: principal, RequestID: "slug-relation-validate-" + uuid.NewString(), Collection: "slug_sources", Input: input(fmt.Sprintf(`{"name":"probe","target":%q}`, id))}); err != nil {
				t.Fatalf("%v validate create with text target %q = %v", principal.Kind, id, err)
			}
			if err := f.records.Validate(ctx, ValidateRequest{Principal: principal, RequestID: "slug-relation-validate-" + uuid.NewString(), Collection: "slug_sources", ID: source, Input: input(fmt.Sprintf(`{"tags":[%q]}`, id))}); err != nil {
				t.Fatalf("%v validate update with text target %q = %v", principal.Kind, id, err)
			}
		}
	}
}
