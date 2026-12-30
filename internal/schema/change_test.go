package schema

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestChangeOwnsCollectionAttributes(t *testing.T) {
	id := uuid.MustParse("01234567-89ab-4def-8abc-0123456789ab")
	alias, kind, system, mode := "posts", CollectionTypeBase, false, ValidationModePostgres
	policy := DefaultRecordIDPolicy()
	create := NewCreateChange(CreateCollectionInput{Name: "posts", RecordID: &policy})
	update := NewUpdateChange(UpdateCollectionInput{
		Name: "articles", CollectionID: &id, CompatibilityName: &alias,
		Type: &kind, System: &system, ValidationMode: &mode, RecordID: &policy,
	})
	id, alias, kind, system, mode = uuid.Nil, "other", CollectionTypeAuth, true, ValidationModePocketBase
	policy.Kind = RecordIDText
	got := update.update
	if *got.CollectionID == uuid.Nil || *got.CompatibilityName != "posts" || *got.Type != CollectionTypeBase ||
		*got.System || *got.ValidationMode != ValidationModePostgres || *got.RecordID != DefaultRecordIDPolicy() ||
		*create.create.RecordID != DefaultRecordIDPolicy() {
		t.Fatal("a caller changed an existing schema intent through its input pointers")
	}
}

func TestChangeDetachesViewInspectionAndPreservesFieldPresence(t *testing.T) {
	id := uuid.MustParse("01234567-89ab-4def-8abc-0123456789ab")
	source := ViewInput{
		Projection: []string{"label"},
		Filter:     &ViewFilter{Args: []ViewFilter{{Value: json.RawMessage(`"draft"`)}}},
		inspection: &SQLViewInspection{
			Dependencies: []uuid.UUID{id},
			Fields: []PlannedField{{
				Default:  json.RawMessage(`"draft"`),
				Options:  FieldOptions{AllowedValues: []string{"draft"}},
				Relation: &PlannedRelation{TargetCollectionID: &id},
			}},
		},
	}
	create := NewCreateChange(CreateCollectionInput{View: &source})
	update := NewUpdateChange(UpdateCollectionInput{View: &source})
	source.Projection[0] = "changed"
	source.Filter.Args[0].Value[1] = 'x'
	source.inspection.Dependencies[0] = uuid.Nil
	source.inspection.Fields[0].Default[1] = 'x'
	source.inspection.Fields[0].Options.AllowedValues[0] = "changed"
	id = uuid.Nil
	for _, view := range []*ViewInput{create.create.View, update.update.View} {
		field := view.inspection.Fields[0]
		if view.Projection[0] != "label" || string(view.Filter.Args[0].Value) != `"draft"` ||
			view.inspection.Dependencies[0] == uuid.Nil || string(field.Default) != `"draft"` ||
			field.Options.AllowedValues[0] != "draft" || *field.Relation.TargetCollectionID == uuid.Nil {
			t.Fatal("a caller changed a view through its original input")
		}
	}
	empty := NewUpdateChange(UpdateCollectionInput{Fields: []FieldInput{}})
	if update.update.Fields != nil || empty.update.Fields == nil {
		t.Fatal("field omission and explicit empty list must stay distinct")
	}
}
