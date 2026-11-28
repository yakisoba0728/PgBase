package realtime

import (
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
	plain := schema.Collection{Fields: []schema.Field{{Name: "title", ColumnName: "title", Type: schema.TypeText}}}
	if got := eventSnapshotJSON(plain); got != "outbox.record_snapshot" {
		t.Fatalf("collection without relations = %s", got)
	}
	single := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	multiple := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	related := schema.Collection{Fields: []schema.Field{
		{ID: single, Name: "owner", ColumnName: "owner", Type: schema.TypeRelation, Relation: &schema.RelationSpec{Cardinality: schema.RelationSingle}},
		{ID: multiple, Name: "tags", ColumnName: "tags", Type: schema.TypeRelation, Relation: &schema.RelationSpec{Cardinality: schema.RelationMultiple}},
	}}
	got := eventSnapshotJSON(related)
	want := `(CASE WHEN jsonb_typeof(outbox.record_snapshot)='object' THEN outbox.record_snapshot||jsonb_build_object('owner',outbox.envelope->'relations'->'` + single.String() + `'->'ids'->0) ELSE outbox.record_snapshot END)`
	if got != want {
		t.Fatalf("eventSnapshotJSON = %s\nwant %s", got, want)
	}
	if strings.Contains(got, multiple.String()) {
		t.Fatalf("multiple relation stored in an edge table was overlaid: %s", got)
	}
}

func TestReferencesACLSnapshotIsSeparateFromACLRecord(t *testing.T) {
	if referencesACLSnapshot(`"acl_record"."title" = $3`) || !referencesACLSnapshot(`"acl_snapshot"."title" = $4`) || referencesACLRecord(`"acl_snapshot"."title" = $4`) {
		t.Fatal("snapshot and current-row aliases must be detected independently")
	}
}
