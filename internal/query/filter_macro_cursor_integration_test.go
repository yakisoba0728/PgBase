//go:build integration

package query

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

// A filter time macro resolves once per traversal: following nextCursor with
// the same "@now" filter continues the walk instead of answering
// invalid_cursor because the clock moved between the requests.
func TestListFollowsCursorWithTimeMacroFilter(t *testing.T) {
	_, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{
		Name:   "macro_cursor_records",
		Fields: []schema.FieldInput{{Name: "title", Type: schema.TypeText}},
	})
	want := make([]string, 0, 3)
	for _, title := range []string{"alpha", "beta", "gamma"} {
		record, err := records.Create(ctx, "macro_cursor_records", map[string]json.RawMessage{
			"title": json.RawMessage(`"` + title + `"`),
		})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, record["id"].(string))
	}

	for _, filter := range []string{"created_at <= @now", "created_at <= @tomorrow && created_at >= @yesterday"} {
		for _, compat := range []bool{false, true} {
			var walked []string
			token := ""
			for page := 0; page <= len(want); page++ {
				result, err := records.List(ctx, ListRequest{
					Principal: testReadPrincipal, Collection: "macro_cursor_records",
					Filter: filter, Limit: 1, Cursor: token, PocketBaseCompatibility: compat,
				})
				if err != nil {
					t.Fatalf("filter %q compat=%v page %d: %v", filter, compat, page+1, err)
				}
				walked = append(walked, recordIDs(result.Items)...)
				if result.NextCursor == "" {
					break
				}
				token = result.NextCursor
			}
			if !reflect.DeepEqual(walked, want) {
				t.Fatalf("filter %q compat=%v walked %v, want %v", filter, compat, walked, want)
			}
		}
	}
}
