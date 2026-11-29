package relation

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestMutationCollectionIDsCoversEveryModifierSpelling(t *testing.T) {
	source, target := uuid.New(), uuid.New()
	collection := schema.Collection{ID: source, Fields: []schema.Field{
		{Name: "title", Type: schema.TypeText},
		{Name: "tags", Type: schema.TypeRelation, Relation: &schema.RelationSpec{TargetCollectionID: target}},
	}}
	for _, key := range []string{"tags", "+tags", "tags+", "tags-"} {
		ids := mutationCollectionIDs(collection, map[string]json.RawMessage{key: json.RawMessage(`[]`)})
		_, hasSource := ids[source]
		_, hasTarget := ids[target]
		if len(ids) != 2 || !hasSource || !hasTarget {
			t.Fatalf("%q locks %v, want source and target", key, ids)
		}
	}
	for _, key := range []string{"title", "+title", "title-", "+", "-", "tag", "+tags+"} {
		if ids := mutationCollectionIDs(collection, map[string]json.RawMessage{key: json.RawMessage(`1`)}); len(ids) != 0 {
			t.Fatalf("%q locks %v, want none", key, ids)
		}
	}
}
