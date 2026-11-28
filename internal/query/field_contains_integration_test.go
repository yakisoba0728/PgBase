//go:build integration

package query

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Native `title ~ subtitle` is a literal substring test, so a '%', '_' or '\'
// stored in subtitle matches only itself. PocketBase compatibility keeps
// PocketBase's LIKE pattern semantics for the other field.
func TestFieldToFieldContainsMatchesLiterally(t *testing.T) {
	_, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "field_contains_records", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText},
		{Name: "subtitle", Type: schema.TypeText},
	}})
	ids := map[string]string{}
	for name, values := range map[string][2]string{
		"percent":        {"plain title", "%"},
		"underscore":     {"plain title", "_"},
		"backslash":      {`plain title`, `\`},
		"literalPercent": {"100% done", "0%"},
		"substring":      {"draft notes", "draft"},
		"other":          {"plain title", "missing"},
	} {
		record, err := records.Create(ctx, "field_contains_records", map[string]json.RawMessage{
			"title": mustJSONText(t, values[0]), "subtitle": mustJSONText(t, values[1]),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = record["id"].(string)
	}
	principal := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	for _, test := range []struct {
		filter string
		compat bool
		want   []string
	}{
		{"title ~ subtitle", false, []string{"literalPercent", "substring"}},
		{"title !~ subtitle", false, []string{"percent", "underscore", "backslash", "other"}},
		{"title ~ subtitle", true, []string{"percent", "underscore", "literalPercent", "substring"}},
	} {
		page, err := records.List(ctx, ListRequest{
			Principal: principal, Collection: "field_contains_records", Filter: test.filter, Limit: 50,
			PocketBaseCompatibility: test.compat,
		})
		if err != nil {
			t.Fatalf("filter %q compat=%v: %v", test.filter, test.compat, err)
		}
		want := make([]string, 0, len(test.want))
		for _, name := range test.want {
			want = append(want, ids[name])
		}
		got := recordIDs(page.Items)
		sort.Strings(got)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("filter %q compat=%v = %v, want %v", test.filter, test.compat, got, test.want)
		}
	}
}

func mustJSONText(t *testing.T, value string) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
