package recordartifact

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestSchemaDigestPreservesV1EncodingAndCatalogOrder(t *testing.T) {
	const rawDefault = `{ "z": 9007199254740993, "a": [1.2300] }`
	first := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	second := uuid.MustParse("a0000000-0000-4000-8000-000000000002")
	target := uuid.MustParse("f0000000-0000-4000-8000-000000000003")
	collection := schema.Collection{Fields: []schema.Field{
		{ID: second, Name: "tags", Type: schema.TypeRelation, Indexed: true, Relation: &schema.RelationSpec{
			TargetCollectionID: target, Cardinality: schema.RelationMultiple, MaxSelect: 3,
			OnDelete: schema.RelationRestrict, ValueCodecVersion: 1,
			Storage: schema.RelationStorage{Name: "physical_name"},
		}},
		{ID: first, Name: "payload", Type: schema.TypeJSONB, Default: json.RawMessage(rawDefault)},
	}}
	// A tied ordinal uses the UUID as a deterministic tiebreaker. The
	// persisted format excludes physical storage and preserves number lexemes.
	const payload = `{"codecVersion":1,"fields":[` +
		`{"id":"10000000-0000-4000-8000-000000000001","name":"payload","type":"jsonb","ordinal":0,"required":false,"unique":false,"indexed":false,"default":{"a":[1.2300],"z":9007199254740993}},` +
		`{"id":"a0000000-0000-4000-8000-000000000002","name":"tags","type":"relation","ordinal":0,"required":false,"unique":false,"indexed":true,"relation":{"targetCollectionId":"f0000000-0000-4000-8000-000000000003","cardinality":"multiple","minSelect":0,"maxSelect":3,"onDelete":"restrict","valueCodecVersion":1}}]}`
	got, err := SchemaDigest(collection)
	if err != nil || got != Digest("pgbase-schema-v1", []byte(payload)) {
		t.Fatalf("schema digest = %x, error = %v", got, err)
	}
	if collection.Fields[0].ID != second || string(collection.Fields[1].Default) != rawDefault {
		t.Fatal("schema digest changed the input catalog")
	}
	empty, err := SchemaDigest(schema.Collection{})
	if err != nil || empty != Digest("pgbase-schema-v1", []byte(`{"codecVersion":1,"fields":[]}`)) {
		t.Fatalf("empty schema digest = %x, error = %v", empty, err)
	}
}

func TestSchemaDigestRejectsInconsistentMetadataInOrdinalOrder(t *testing.T) {
	for _, field := range []schema.Field{
		{Type: schema.TypeRelation},
		{Type: schema.TypeText, Relation: &schema.RelationSpec{}},
	} {
		invalidDefault := schema.Field{Ordinal: 1, Type: schema.TypeJSONB, Default: json.RawMessage("null false")}
		collection := schema.Collection{Fields: []schema.Field{invalidDefault, field}}
		if _, err := SchemaDigest(collection); err == nil || err.Error() != "encode schema digest: invalid relation" {
			t.Fatalf("relation error = %v", err)
		}
		collection.Fields[1].Ordinal = 2
		if _, err := SchemaDigest(collection); err == nil || err.Error() != "encode schema digest: invalid default" {
			t.Fatalf("default error = %v", err)
		}
	}
}
