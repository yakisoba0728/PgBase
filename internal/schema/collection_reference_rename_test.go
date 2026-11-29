package schema

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRenameRuleCollectionReferencesSkipsLiteralValues(t *testing.T) {
	document := map[string]any{
		"field":      "@collection.old_name.title",
		"otherField": "@collection.old_name.slug",
		"value":      "@collection.old_name.literal",
		"args": []any{map[string]any{
			"pocketbase": "@collection.old_name.enabled = true && title = '@collection.old_name.literal'",
		}},
	}
	if !renameRuleCollectionReferences(document, "old_name", "new_name", nil) {
		t.Fatal("reference rename reported no change")
	}
	if document["field"] != "@collection.new_name.title" || document["otherField"] != "@collection.new_name.slug" || document["value"] != "@collection.old_name.literal" {
		t.Fatalf("renamed document = %#v", document)
	}
	source := `@collection.old_name.enabled = true && title = '@collection.old_name.literal'`
	if got := replaceRuleSource(source, "@collection.old_name.", "@collection.new_name."); got != `@collection.new_name.enabled = true && title = '@collection.old_name.literal'` {
		t.Fatalf("renamed source = %q", got)
	}
}

func TestViewRenameValidatesTheTargetName(t *testing.T) {
	id := uuid.New()
	view := Collection{ID: id, Name: "rename_view", TableName: "rename_view", Type: CollectionTypeView, View: &ViewSpec{SQL: "select 1"}}
	_, err := CompilePlan(planTestCatalog(1, view), NewUpdateChange(UpdateCollectionInput{CollectionID: &id, Name: "Invalid name"}))
	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("invalid view rename error = %#v", err)
	}
}

func TestRenameRuleCollectionReferencesRewritesStoredExpression(t *testing.T) {
	document := map[string]any{"list": map[string]any{
		"op": "any_eq", "field": "@collection.old_name.user", "auth": "id",
		"expression": "@collection.old_name.user ?= @request.auth.id && note = '@collection.old_name.x'",
	}}
	if !renameRuleCollectionReferences(document, "old_name", "new_name", nil) {
		t.Fatal("reference rename reported no change")
	}
	rule := document["list"].(map[string]any)
	if rule["field"] != "@collection.new_name.user" || rule["expression"] != "@collection.new_name.user ?= @request.auth.id && note = '@collection.old_name.x'" {
		t.Fatalf("renamed rule without a parser = %#v", rule)
	}

	// With a parser installed, the source is rewritten path by path through it.
	paths := []string{}
	parser := func(source string, rewrite func(string) string) (string, json.RawMessage, bool) {
		paths = append(paths, rewrite("@collection.old_name.user"), rewrite("@collection.old_named.user"), rewrite("note"))
		return "parsed:" + source, nil, true
	}
	document = map[string]any{"list": map[string]any{"op": "any_eq", "field": "@collection.old_name.user", "auth": "id", "expression": "source"}}
	renameRuleCollectionReferences(document, "old_name", "new_name", parser)
	if got := document["list"].(map[string]any)["expression"]; got != "parsed:source" || strings.Join(paths, ",") != "@collection.new_name.user,@collection.old_named.user,note" {
		t.Fatalf("parser rewrite = %v, paths %v", got, paths)
	}
}
