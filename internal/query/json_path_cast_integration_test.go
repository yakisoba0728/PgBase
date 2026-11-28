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

// JSON fields hold whatever clients wrote. A numeric or boolean filter on a
// JSON path must skip rows whose value that type cannot read instead of
// failing every caller's request with 22P02, while every value the cast
// accepted before still matches the same way.
func TestJSONPathNumericAndBooleanFiltersSkipUncastableValues(t *testing.T) {
	_, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "json_cast_records", Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText},
		{Name: "payload", Type: schema.TypeJSONB},
	}})
	ids := map[string]string{}
	for name, payload := range map[string]string{
		"number":       `{"score":7,"active":true}`,
		"numericText":  `{"score":"8","active":"yes"}`,
		"low":          `{"score":3,"active":false}`,
		"text":         `{"score":"n/a","active":"maybe"}`,
		"object":       `{"score":{"x":1},"active":{"x":true}}`,
		"array":        `{"score":[1],"active":[true]}`,
		"booleanScore": `{"score":true,"active":1}`,
		"empty":        `{"score":"","active":""}`,
		"missing":      `{}`,
	} {
		record, err := records.Create(ctx, "json_cast_records", map[string]json.RawMessage{
			"name": json.RawMessage(`"` + name + `"`), "payload": json.RawMessage(payload),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = record["id"].(string)
	}
	principal := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	for _, test := range []struct {
		filter string
		want   []string
	}{
		{"payload.score > 5", []string{"number", "numericText"}},
		{"payload.score <= 5", []string{"low"}},
		{"payload.active = true", []string{"number", "numericText", "booleanScore"}},
		{"payload.active = false", []string{"low"}},
		{"payload.score = 'n/a'", []string{"text"}},
	} {
		for _, compat := range []bool{false, true} {
			page, err := records.List(ctx, ListRequest{
				Principal: principal, Collection: "json_cast_records", Filter: test.filter, Limit: 50,
				PocketBaseCompatibility: compat,
			})
			if err != nil {
				t.Fatalf("filter %q compat=%v: %v", test.filter, compat, err)
			}
			want := make([]string, 0, len(test.want))
			for _, name := range test.want {
				want = append(want, ids[name])
			}
			got := recordIDs(page.Items)
			sort.Strings(got)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("filter %q compat=%v = %v, want %v", test.filter, compat, got, test.want)
			}
		}
	}
}
