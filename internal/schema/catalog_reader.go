package schema

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
)

// A reader belongs to one catalog load. Each stage closes its rows before
// the next query so the same connection can serve the whole snapshot.
type catalogReader struct {
	db          database.DBTX
	collections map[string]Collection
	names       map[uuid.UUID]string
	fields      map[uuid.UUID]catalogFieldLocation
}

type catalogFieldLocation struct {
	collectionID   uuid.UUID
	collectionName string
	fieldIndex     int
}

func (r *catalogReader) readCollections(ctx context.Context) error {
	var hasCompatibility bool
	if err := r.db.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='collections' and column_name='validation_mode')`).Scan(&hasCompatibility); err != nil {
		return err
	}
	collectionMetadata := "null::text, 'base'::text, false, 'postgres'::text, '{\"kind\":\"uuid\"}'::jsonb"
	if hasCompatibility {
		var hasRecordID bool
		if err := r.db.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='collections' and column_name='record_id')`).Scan(&hasRecordID); err != nil {
			return err
		}
		collectionMetadata = "compatibility_name, collection_type, system, validation_mode, '{\"kind\":\"uuid\"}'::jsonb"
		if hasRecordID {
			collectionMetadata = "compatibility_name, collection_type, system, validation_mode, record_id"
		}
	}
	rows, err := r.db.Query(ctx, `select id, name, table_name, `+collectionMetadata+`, created_at from pgbase_meta.collections order by name`)
	if err != nil {
		return fmt.Errorf("read collections: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var collection Collection
		var compatibilityName *string
		var recordIDJSON []byte
		if err := rows.Scan(&collection.ID, &collection.Name, &collection.TableName, &compatibilityName, &collection.Type, &collection.System, &collection.ValidationMode, &recordIDJSON, &collection.CreatedAt); err != nil {
			return fmt.Errorf("scan collection: %w", err)
		}
		if compatibilityName != nil {
			collection.CompatibilityName = *compatibilityName
		}
		if err := json.Unmarshal(recordIDJSON, &collection.RecordID); err != nil {
			return fmt.Errorf("decode record identity policy: %w", err)
		}
		collection.RecordID, err = NormalizeRecordIDPolicy(&collection.RecordID)
		if err != nil {
			return fmt.Errorf("normalize record identity policy: %w", err)
		}
		collection.CreatedAt = collection.CreatedAt.UTC()
		collection.Fields = []Field{}
		r.collections[collection.Name] = collection
		r.names[collection.ID] = collection.Name
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate collections: %w", err)
	}
	return nil
}

func (r *catalogReader) readViews(ctx context.Context) error {
	var hasViews bool
	if err := r.db.QueryRow(ctx, `select to_regclass('pgbase_meta.collection_views') is not null`).Scan(&hasViews); err != nil {
		return err
	}
	if !hasViews {
		return nil
	}

	var hasSQLViews bool
	if err := r.db.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='collection_views' and column_name='sql')`).Scan(&hasSQLViews); err != nil {
		return err
	}
	query := `select collection_id,source_collection_id,projection,filter_json,null::text,null::uuid[] from pgbase_meta.collection_views`
	if hasSQLViews {
		query = `select collection_id,source_collection_id,projection,filter_json,sql,dependencies from pgbase_meta.collection_views`
	}
	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return fmt.Errorf("read collection views: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var collectionID uuid.UUID
		var sourceID *uuid.UUID
		var projection []string
		var raw []byte
		var sql *string
		var dependencies []uuid.UUID
		if err := rows.Scan(&collectionID, &sourceID, &projection, &raw, &sql, &dependencies); err != nil {
			return err
		}
		name, ok := r.names[collectionID]
		if !ok {
			return errCatalogIntegrity
		}
		if sql != nil {
			collection := r.collections[name]
			collection.View = &ViewSpec{SQL: *sql, Dependencies: append([]uuid.UUID(nil), dependencies...)}
			r.collections[name] = collection
			continue
		}
		if sourceID == nil {
			return errCatalogIntegrity
		}
		sourceName, sourceOK := r.names[*sourceID]
		if !sourceOK {
			return errCatalogIntegrity
		}
		var filter *ViewFilter
		if len(raw) > 0 {
			var value ViewFilter
			if json.Unmarshal(raw, &value) != nil {
				return errCatalogIntegrity
			}
			filter = &value
		}
		collection := r.collections[name]
		collection.View = &ViewSpec{SourceCollectionID: *sourceID, Source: sourceName, Projection: append([]string(nil), projection...), Filter: filter}
		r.collections[name] = collection
	}
	return rows.Err()
}

func (r *catalogReader) readFields(ctx context.Context) error {
	var hasFieldOptions, hasFieldPresentation, hasFieldSystem bool
	if err := r.db.QueryRow(ctx, `select
		exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='fields' and column_name='options_json'),
		exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='fields' and column_name='hidden'),
		exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='fields' and column_name='system')`).Scan(&hasFieldOptions, &hasFieldPresentation, &hasFieldSystem); err != nil {
		return fmt.Errorf("inspect field metadata capabilities: %w", err)
	}
	optionsExpression := "'{}'::jsonb"
	if hasFieldOptions {
		optionsExpression = "options_json"
	}
	presentationExpression := "false, false, ''::text"
	if hasFieldPresentation {
		presentationExpression = "hidden, presentable, help"
	}
	systemExpression := "false"
	if hasFieldSystem {
		systemExpression = "system"
	}
	rows, err := r.db.Query(ctx, `select id, collection_id, name, column_name, field_type,
		required, is_unique, is_indexed, has_default, default_json, ordinal, `+optionsExpression+`, `+presentationExpression+`, `+systemExpression+`
		from pgbase_meta.fields order by collection_id, ordinal`)
	if err != nil {
		return fmt.Errorf("read collection fields: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var field Field
		var collectionID uuid.UUID
		var hasDefault bool
		var defaultJSON []byte
		var optionsJSON []byte
		if err := rows.Scan(
			&field.ID, &collectionID, &field.Name, &field.ColumnName, &field.Type,
			&field.Required, &field.Unique, &field.Indexed, &hasDefault, &defaultJSON, &field.Ordinal, &optionsJSON, &field.Hidden, &field.Presentable, &field.Help, &field.System,
		); err != nil {
			return fmt.Errorf("scan collection field: %w", err)
		}
		if hasDefault {
			field.Default = append(json.RawMessage(nil), defaultJSON...)
		}
		if err := json.Unmarshal(optionsJSON, &field.Options); err != nil {
			return errCatalogIntegrity
		}
		name, ok := r.names[collectionID]
		if !ok {
			return fmt.Errorf("collection field references unknown collection")
		}
		collection := r.collections[name]
		if _, exists := r.fields[field.ID]; exists {
			return errCatalogIntegrity
		}
		r.fields[field.ID] = catalogFieldLocation{
			collectionID:   collectionID,
			collectionName: name,
			fieldIndex:     len(collection.Fields),
		}
		collection.Fields = append(collection.Fields, field)
		r.collections[name] = collection
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate collection fields: %w", err)
	}
	return nil
}

func (r *catalogReader) readRelations(ctx context.Context) error {
	rows, err := r.db.Query(ctx, `select field_id, source_collection_id,
		target_collection_id, cardinality, min_select, max_select, on_delete,
		value_codec_version, storage_kind, storage_name
		from pgbase_meta.field_relations`)
	if err != nil {
		return fmt.Errorf("read relation metadata: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var fieldID, sourceCollectionID uuid.UUID
		var spec RelationSpec
		if err := rows.Scan(
			&fieldID,
			&sourceCollectionID,
			&spec.TargetCollectionID,
			&spec.Cardinality,
			&spec.MinSelect,
			&spec.MaxSelect,
			&spec.OnDelete,
			&spec.ValueCodecVersion,
			&spec.Storage.Kind,
			&spec.Storage.Name,
		); err != nil {
			return errCatalogIntegrity
		}

		location, ok := r.fields[fieldID]
		if !ok || location.collectionID != sourceCollectionID {
			return errCatalogIntegrity
		}
		if _, ok := r.names[spec.TargetCollectionID]; !ok {
			return errCatalogIntegrity
		}

		collection := r.collections[location.collectionName]
		field := collection.Fields[location.fieldIndex]
		if field.Type != TypeRelation || field.Relation != nil || !relationFieldMatchesSpec(field, spec) {
			return errCatalogIntegrity
		}
		if err := ValidateRelationSpec("field", spec); err != nil {
			return fmt.Errorf("%w: %w", errCatalogIntegrity, err)
		}

		field.Relation = clonePointer(&spec)
		collection.Fields[location.fieldIndex] = field
		r.collections[location.collectionName] = collection
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate relation metadata: %w", err)
	}
	return nil
}

func (r *catalogReader) readIndexes(ctx context.Context) error {
	var hasCompoundIndexes bool
	if err := r.db.QueryRow(ctx, `select to_regclass('pgbase_meta.compound_indexes') is not null and to_regclass('pgbase_meta.compound_index_fields') is not null`).Scan(&hasCompoundIndexes); err != nil {
		return fmt.Errorf("inspect compound index metadata: %w", err)
	}
	if !hasCompoundIndexes {
		return nil
	}

	var hasAdvancedIndexSpec bool
	if err := r.db.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema='pgbase_meta' and table_name='compound_indexes' and column_name='spec')`).Scan(&hasAdvancedIndexSpec); err != nil {
		return err
	}

	query := `select i.id,i.collection_id,i.name,i.index_name,i.is_unique,f.name
			from pgbase_meta.compound_indexes i join pgbase_meta.compound_index_fields m on m.index_id=i.id
			join pgbase_meta.fields f on f.id=m.field_id order by i.collection_id,i.name,m.ordinal`
	kind := "compound"
	if hasAdvancedIndexSpec {
		query = `select id,collection_id,name,index_name,is_unique,spec from pgbase_meta.compound_indexes order by collection_id,name`
		kind = "advanced"
	}
	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return fmt.Errorf("read %s indexes: %w", kind, err)
	}
	defer rows.Close()

	// Legacy metadata has one row per field, ordered by key position.
	type indexLocation struct {
		collection string
		position   int
	}
	locations := make(map[uuid.UUID]indexLocation)
	for rows.Next() {
		var index Index
		var collectionID uuid.UUID
		var field string
		var raw []byte
		var detail any = &field
		if hasAdvancedIndexSpec {
			detail = &raw
		}
		if err := rows.Scan(&index.ID, &collectionID, &index.Name, &index.IndexName, &index.Unique, detail); err != nil {
			return err
		}
		name, ok := r.names[collectionID]
		if !ok {
			return errCatalogIntegrity
		}
		collection := r.collections[name]
		if hasAdvancedIndexSpec {
			if err := decodeIndexSpec(&index, raw); err != nil {
				return err
			}
			collection.Indexes = append(collection.Indexes, index)
		} else {
			location, exists := locations[index.ID]
			if !exists {
				location = indexLocation{collection: name, position: len(collection.Indexes)}
				locations[index.ID] = location
				collection.Indexes = append(collection.Indexes, index)
			}
			if location.collection != name {
				return errCatalogIntegrity
			}
			stored := &collection.Indexes[location.position]
			stored.Fields = append(stored.Fields, field)
		}
		r.collections[name] = collection
	}
	return rows.Err()
}

func decodeIndexSpec(index *Index, raw []byte) error {
	var spec storedIndexSpec
	if json.Unmarshal(raw, &spec) != nil || spec.Name != index.Name || spec.Unique != index.Unique {
		return errCatalogIntegrity
	}
	dependencies := spec.Dependencies
	if len(dependencies) == 0 {
		dependencies = spec.Fields
	}
	index.Fields = append([]string(nil), dependencies...)
	index.Keys = append([]IndexKeyInput(nil), spec.Keys...)
	index.Where = spec.Where
	index.RawSQL = spec.RawSQL
	return nil
}
