package schema

import (
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestDecodeIndexSpecRetainsIdentityAndDependencies(t *testing.T) {
	base := Index{ID: uuid.New(), Name: "scope", IndexName: "idx_scope", Unique: true}
	for _, tc := range []struct {
		name string
		spec string
		want Index
	}{
		{
			name: "simple field list",
			spec: `{"name":"scope","unique":true,"fields":["owner","title"]}`,
			want: Index{Fields: []string{"owner", "title"}},
		},
		{
			name: "expression and predicate dependencies",
			spec: `{"name":"scope","unique":true,"fields":["title"],"dependencies":["title","archived"],"keys":[{"expression":"lower(title)","order":"desc"}],"where":"archived = false"}`,
			want: Index{Fields: []string{"title", "archived"}, Keys: []IndexKeyInput{{Expression: "lower(title)", Order: "desc"}}, Where: "archived = false"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := base
			if err := decodeIndexSpec(&index, []byte(tc.spec)); err != nil {
				t.Fatal(err)
			}
			want := tc.want
			want.ID, want.IndexName, want.Name, want.Unique = base.ID, base.IndexName, base.Name, base.Unique
			if !reflect.DeepEqual(index, want) {
				t.Fatalf("got %#v, want %#v", index, want)
			}
		})
	}
}

func TestDecodeIndexSpecRejectsInconsistentMetadata(t *testing.T) {
	for _, raw := range []string{`{`, `{"name":"wrong","unique":true}`, `{"name":"scope","unique":false}`} {
		index := Index{Name: "scope", Unique: true}
		if err := decodeIndexSpec(&index, []byte(raw)); !errors.Is(err, errCatalogIntegrity) {
			t.Fatalf("decodeIndexSpec(%s) = %v, want catalog integrity error", raw, err)
		}
	}
}
