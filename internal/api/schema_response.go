package api

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type plannedFieldResponse struct {
	ID          uuid.UUID                `json:"id,omitzero"`
	Options     schema.FieldOptions      `json:"options,omitzero"`
	Name        string                   `json:"name"`
	Type        schema.FieldType         `json:"type"`
	Required    bool                     `json:"required"`
	Unique      bool                     `json:"unique"`
	Indexed     bool                     `json:"indexed"`
	Default     json.RawMessage          `json:"default,omitempty"`
	Relation    *plannedRelationResponse `json:"relation,omitempty"`
	Ordinal     int                      `json:"ordinal"`
	Hidden      bool                     `json:"hidden"`
	Presentable bool                     `json:"presentable"`
	Help        string                   `json:"help,omitempty"`
	System      bool                     `json:"system,omitempty"`
}

type relationStorageResponse struct {
	Kind schema.RelationStorageKind `json:"kind"`
	Name string                     `json:"name"`
}

type plannedRelationResponse struct {
	TargetCollection   string                      `json:"targetCollection"`
	TargetCollectionID *uuid.UUID                  `json:"targetCollectionId,omitempty"`
	Cardinality        schema.RelationCardinality  `json:"cardinality"`
	MinSelect          int                         `json:"minSelect"`
	MaxSelect          int                         `json:"maxSelect"`
	OnDelete           schema.RelationDeleteAction `json:"onDelete"`
	ValueCodecVersion  int                         `json:"valueCodecVersion"`
	Storage            relationStorageResponse     `json:"storage"`
}

type plannedCollectionResponse struct {
	Name              string                 `json:"name"`
	CompatibilityName string                 `json:"compatibilityName,omitempty"`
	Type              schema.CollectionType  `json:"type"`
	System            bool                   `json:"system,omitempty"`
	ValidationMode    schema.ValidationMode  `json:"validationMode"`
	RecordID          *schema.RecordIDPolicy `json:"recordId,omitempty"`
	TableName         string                 `json:"tableName"`
	Fields            []plannedFieldResponse `json:"fields"`
	Indexes           []schema.PlannedIndex  `json:"indexes,omitempty"`
	View              *schema.PlannedView    `json:"view,omitempty"`
}

type schemaPlanResponse struct {
	BaseVersion int64                     `json:"baseVersion"`
	Checksum    string                    `json:"checksum"`
	Definition  plannedCollectionResponse `json:"definition"`
	SQL         []string                  `json:"sql"`
}

type fieldResponse struct {
	Options     schema.FieldOptions `json:"options,omitzero"`
	ID          uuid.UUID           `json:"id"`
	Name        string              `json:"name"`
	ColumnName  string              `json:"columnName"`
	Type        schema.FieldType    `json:"type"`
	Required    bool                `json:"required"`
	Unique      bool                `json:"unique"`
	Indexed     bool                `json:"indexed"`
	Default     json.RawMessage     `json:"default,omitempty"`
	Relation    *relationResponse   `json:"relation,omitempty"`
	Ordinal     int                 `json:"ordinal"`
	Hidden      bool                `json:"hidden"`
	Presentable bool                `json:"presentable"`
	Help        string              `json:"help,omitempty"`
	System      bool                `json:"system,omitempty"`
}

type relationResponse struct {
	TargetCollectionID uuid.UUID                   `json:"targetCollectionId"`
	Cardinality        schema.RelationCardinality  `json:"cardinality"`
	MinSelect          int                         `json:"minSelect"`
	MaxSelect          int                         `json:"maxSelect"`
	OnDelete           schema.RelationDeleteAction `json:"onDelete"`
	ValueCodecVersion  int                         `json:"valueCodecVersion"`
	Storage            relationStorageResponse     `json:"storage"`
}

type collectionResponse struct {
	ID                uuid.UUID              `json:"id"`
	Name              string                 `json:"name"`
	CompatibilityName string                 `json:"compatibilityName,omitempty"`
	Type              schema.CollectionType  `json:"type,omitempty"`
	System            bool                   `json:"system,omitempty"`
	ValidationMode    schema.ValidationMode  `json:"validationMode,omitempty"`
	RecordID          *schema.RecordIDPolicy `json:"recordId,omitempty"`
	TableName         string                 `json:"tableName"`
	Fields            []fieldResponse        `json:"fields"`
	Indexes           []schema.Index         `json:"indexes,omitempty"`
	View              *schema.ViewSpec       `json:"view,omitempty"`
	CreatedAt         time.Time              `json:"createdAt"`
}

type collectionDeleteResponse struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

func plannedCollectionDTO(collection schema.PlannedCollection) plannedCollectionResponse {
	fields := make([]plannedFieldResponse, 0, len(collection.Fields))
	for _, field := range collection.Fields {
		fields = append(fields, plannedFieldResponse{
			ID: field.ID, Options: field.Options,
			Name: field.Name, Type: field.Type, Required: field.Required, Unique: field.Unique,
			Indexed: field.Indexed, Default: append(json.RawMessage(nil), field.Default...),
			Relation: plannedRelationDTO(field.Relation), Ordinal: field.Ordinal, Hidden: field.Hidden, Presentable: field.Presentable, Help: field.Help, System: field.System,
		})
	}
	return plannedCollectionResponse{
		Name: collection.Name, CompatibilityName: collection.CompatibilityName,
		Type: collection.Type, System: collection.System, ValidationMode: collection.ValidationMode,
		RecordID: recordIDPolicyDTO(collection.RecordID), TableName: collection.TableName,
		Fields: fields, Indexes: append([]schema.PlannedIndex(nil), collection.Indexes...), View: collection.View,
	}
}

func collectionDTO(collection schema.Collection) collectionResponse {
	fields := make([]fieldResponse, 0, len(collection.Fields))
	for _, field := range collection.Fields {
		fields = append(fields, fieldResponse{
			Options: field.Options,
			ID:      field.ID, Name: field.Name, ColumnName: field.ColumnName, Type: field.Type,
			Required: field.Required, Unique: field.Unique, Indexed: field.Indexed,
			Default:  append(json.RawMessage(nil), field.Default...),
			Relation: relationDTO(field.Relation), Ordinal: field.Ordinal, Hidden: field.Hidden, Presentable: field.Presentable, Help: field.Help, System: field.System,
		})
	}
	return collectionResponse{
		ID: collection.ID, Name: collection.Name, CompatibilityName: collection.CompatibilityName, Type: collection.Type, System: collection.System, ValidationMode: collection.ValidationMode, RecordID: recordIDPolicyDTO(collection.RecordID), TableName: collection.TableName,
		Fields: fields, Indexes: append([]schema.Index(nil), collection.Indexes...), View: collection.View, CreatedAt: collection.CreatedAt.UTC(),
	}
}

func recordIDPolicyDTO(policy schema.RecordIDPolicy) *schema.RecordIDPolicy {
	if policy.Kind != schema.RecordIDText {
		return nil
	}
	copy := policy
	return &copy
}

func plannedRelationDTO(relation *schema.PlannedRelation) *plannedRelationResponse {
	if relation == nil {
		return nil
	}
	var targetCollectionID *uuid.UUID
	if relation.TargetCollectionID != nil {
		value := *relation.TargetCollectionID
		targetCollectionID = &value
	}
	return &plannedRelationResponse{
		TargetCollection:   relation.TargetCollection,
		TargetCollectionID: targetCollectionID,
		Cardinality:        relation.Cardinality,
		MinSelect:          relation.MinSelect,
		MaxSelect:          relation.MaxSelect,
		OnDelete:           relation.OnDelete,
		ValueCodecVersion:  relation.ValueCodecVersion,
		Storage:            relationStorageDTO(relation.Storage),
	}
}

func relationDTO(relation *schema.RelationSpec) *relationResponse {
	if relation == nil {
		return nil
	}
	return &relationResponse{
		TargetCollectionID: relation.TargetCollectionID,
		Cardinality:        relation.Cardinality,
		MinSelect:          relation.MinSelect,
		MaxSelect:          relation.MaxSelect,
		OnDelete:           relation.OnDelete,
		ValueCodecVersion:  relation.ValueCodecVersion,
		Storage:            relationStorageDTO(relation.Storage),
	}
}

func relationStorageDTO(storage schema.RelationStorage) relationStorageResponse {
	return relationStorageResponse{Kind: storage.Kind, Name: storage.Name}
}
