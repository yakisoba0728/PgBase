package realtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestReferencesACLRecordIsConservative(t *testing.T) {
	for sql, want := range map[string]bool{
		"true":                         false,
		"false":                        false,
		"event.owner_user_id=$3":       false,
		`"event"."owner_user_id" = $3`: false,
		`"acl_record"."title" = $3`:    true,
		`acl_record.title = $3`:        true,
		`(true) AND (EXISTS (SELECT 1 FROM app."tags" t WHERE t.id = ANY("acl_record"."tags")))`: true,
		// A longer alias that merely contains the name still keeps the join.
		`"acl_record_target"."id" = $4`: true,
	} {
		if got := referencesACLRecord(sql); got != want {
			t.Errorf("referencesACLRecord(%q) = %t, want %t", sql, got, want)
		}
	}
}

func TestEventSnapshotRestoresSingleRelationColumns(t *testing.T) {
	plain := schema.Collection{Fields: []schema.Field{
		{Name: "title", ColumnName: "title", Type: schema.TypeText},
		{Name: "content", ColumnName: "content", Type: schema.TypeEditor},
		{Name: "data", ColumnName: "data", Type: schema.TypeJSONB},
		{Name: "place", ColumnName: "place", Type: schema.TypeGeoPoint},
		{Name: "attachment", ColumnName: "attachment", Type: schema.TypeFile},
	}}
	if got := eventSnapshotJSON(plain); got != "outbox.record_snapshot" {
		t.Fatalf("collection of columns that accept any JSON value = %s", got)
	}
	single := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	multiple := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	related := schema.Collection{Fields: []schema.Field{
		{ID: single, Name: "owner", ColumnName: "owner", Type: schema.TypeRelation, Relation: &schema.RelationSpec{Cardinality: schema.RelationSingle}},
		{ID: multiple, Name: "tags", ColumnName: "tags", Type: schema.TypeRelation, Relation: &schema.RelationSpec{Cardinality: schema.RelationMultiple}},
	}}
	got := eventSnapshotJSON(related)
	target := `outbox.envelope->'relations'->'` + single.String() + `'->'ids'->0`
	want := `(CASE WHEN jsonb_typeof(outbox.record_snapshot)='object' THEN outbox.record_snapshot||jsonb_build_object('owner',CASE WHEN pg_input_is_valid(` + target + `#>>'{}','uuid') THEN ` + target + ` END) ELSE outbox.record_snapshot END)`
	if got != want {
		t.Fatalf("eventSnapshotJSON = %s\nwant %s", got, want)
	}
	if strings.Contains(got, multiple.String()) {
		t.Fatalf("multiple relation stored in an edge table was overlaid: %s", got)
	}
}

// A field dropped and added back with another type reuses its column name, so
// every column that can reject a JSON value is guarded before the snapshot is
// cast to the current row type.
func TestEventSnapshotGuardsColumnsThatCanRejectAValue(t *testing.T) {
	for fieldType, columnType := range map[schema.FieldType]string{
		schema.TypeBoolean:     "boolean",
		schema.TypeInteger:     "integer",
		schema.TypeBigInt:      "bigint",
		schema.TypeNumeric:     "numeric",
		schema.TypeUUID:        "uuid",
		schema.TypeTimestampTZ: "timestamptz",
		schema.TypeAutoDate:    "timestamptz",
	} {
		collection := schema.Collection{Fields: []schema.Field{{Name: "it's", ColumnName: "it's", Type: fieldType}}}
		want := `(CASE WHEN jsonb_typeof(outbox.record_snapshot)='object' THEN outbox.record_snapshot||jsonb_build_object('it''s',CASE WHEN pg_input_is_valid(outbox.record_snapshot->>'it''s','` + columnType + `') THEN outbox.record_snapshot->'it''s' END) ELSE outbox.record_snapshot END)`
		if got := eventSnapshotJSON(collection); got != want {
			t.Errorf("%s field: eventSnapshotJSON = %s\nwant %s", fieldType, got, want)
		}
	}
}

func TestEventSnapshotSplitsLargeOverlays(t *testing.T) {
	fields := make([]schema.Field, 0, 120)
	for index := range 120 {
		name := fmt.Sprintf("n%d", index)
		fields = append(fields, schema.Field{Name: name, ColumnName: name, Type: schema.TypeInteger})
	}
	got := eventSnapshotJSON(schema.Collection{Fields: fields})
	if count := strings.Count(got, "jsonb_build_object("); count != 3 {
		t.Fatalf("120 guarded columns built %d objects, want 3 of at most 50 pairs: %s", count, got)
	}
}

func TestReferencesACLSnapshotIsSeparateFromACLRecord(t *testing.T) {
	if referencesACLSnapshot(`"acl_record"."title" = $3`) || !referencesACLSnapshot(`"acl_snapshot"."title" = $4`) || referencesACLRecord(`"acl_snapshot"."title" = $4`) {
		t.Fatal("snapshot and current-row aliases must be detected independently")
	}
}
