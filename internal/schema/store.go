package schema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

type Store struct {
	db database.DBTX
	// ruleSource rewrites stored rule expressions on renames; nil falls back
	// to the token-aware collection prefix rewrite and drops field-renamed text.
	ruleSource RuleSourceRewriter
}

type storedIndexSpec struct {
	IndexInput
	Dependencies []string `json:"dependencies,omitempty"`
}

var errCatalogIntegrity = errors.New("catalog integrity violation")

func NewStore(db database.DBTX) *Store { return &Store{db: db} }

func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	return s.schemaVersion(ctx, "")
}

// PinnedSchemaVersion takes a shared row lock for the caller transaction.
// Schema writers take the matching exclusive lock before DDL, so the catalog
// metadata and physical collection tables cannot change underneath a record
// operation. Under repeatable-read, a reader that waited behind a committed
// writer receives PostgreSQL's serialization failure and retries with a fresh
// snapshot instead of using a stale catalog.
func (s *Store) PinnedSchemaVersion(ctx context.Context) (int64, error) {
	return s.schemaVersion(ctx, " FOR SHARE")
}

// LockedSchemaVersion takes the exclusive side of the catalog/record lock
// order and must be acquired before executing collection DDL.
func (s *Store) LockedSchemaVersion(ctx context.Context) (int64, error) {
	return s.schemaVersion(ctx, " FOR UPDATE")
}

func (s *Store) schemaVersion(ctx context.Context, lockClause string) (int64, error) {
	var version int64
	if err := s.db.QueryRow(ctx, `select version from pgbase_meta.schema_state where singleton`+lockClause).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func (s *Store) ReadCatalog(ctx context.Context, version int64) (Catalog, error) {
	r := catalogReader{
		db:          s.db,
		collections: make(map[string]Collection),
		names:       make(map[uuid.UUID]string),
		fields:      make(map[uuid.UUID]catalogFieldLocation),
	}
	if err := r.readCollections(ctx); err != nil {
		return Catalog{}, err
	}
	if err := r.readViews(ctx); err != nil {
		return Catalog{}, err
	}
	if err := r.readFields(ctx); err != nil {
		return Catalog{}, err
	}
	if err := r.readRelations(ctx); err != nil {
		return Catalog{}, err
	}
	if err := r.readIndexes(ctx); err != nil {
		return Catalog{}, err
	}
	for _, collection := range r.collections {
		for _, field := range collection.Fields {
			if (field.Type == TypeRelation) != (field.Relation != nil) {
				return Catalog{}, errCatalogIntegrity
			}
		}
	}
	return Catalog{Version: version, Collections: r.collections, Incoming: buildIncomingIndex(r.collections)}, nil
}

func (s *Store) InsertCollection(ctx context.Context, collection Collection, definition PlannedCollection, createdAt time.Time) error {
	if collection.Type == "" {
		if collection.View != nil {
			collection.Type = CollectionTypeView
		} else {
			collection.Type = CollectionTypeBase
		}
	}
	if collection.ValidationMode == "" {
		collection.ValidationMode = ValidationModePostgres
	}
	recordIDJSON, err := normalizedRecordIDJSON(&collection)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `insert into pgbase_meta.collections
		(id, name, table_name, compatibility_name, collection_type, system, validation_mode, record_id, status, created_at, updated_at)
		values ($1, $2, $3, nullif($4,''), $5, $6, $7, $8::jsonb, 'active', $9, $9)`,
		collection.ID, collection.Name, collection.TableName, collection.CompatibilityName, collection.Type, collection.System, collection.ValidationMode, recordIDJSON, createdAt); err != nil {
		return fmt.Errorf("insert collection metadata: %w", err)
	}
	if err := s.insertFieldMetadata(ctx, collection, definition, createdAt); err != nil {
		return err
	}
	if collection.View != nil {
		encoded, err := encodeViewFilter(collection.View.Filter)
		if err != nil {
			return err
		}
		var source any = collection.View.SourceCollectionID
		var projection any = collection.View.Projection
		if collection.View.SQL != "" {
			source, projection = nil, nil
		}
		if _, err := s.db.Exec(ctx, `insert into pgbase_meta.collection_views(collection_id,source_collection_id,projection,filter_json,sql,dependencies,created_at) values($1,$2,$3,$4::jsonb,$5,$6,$7)`, collection.ID, source, projection, encoded, nullableString(collection.View.SQL), nullableUUIDs(collection.View.Dependencies), createdAt); err != nil {
			return fmt.Errorf("insert collection view metadata: %w", err)
		}
	}
	return s.insertMembershipMetadata(ctx, collection.ID, createdAt)
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableUUIDs(values []uuid.UUID) any {
	if values == nil {
		return nil
	}
	return values
}

func (s *Store) UpdateCollection(ctx context.Context, collection Collection, definition PlannedCollection, updatedAt time.Time) error {
	if collection.ValidationMode == "" {
		collection.ValidationMode = ValidationModePostgres
	}
	recordIDJSON, err := normalizedRecordIDJSON(&collection)
	if err != nil {
		return err
	}
	if err := s.renameCollectionReferences(ctx, collection.ID, collection.Name); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `update pgbase_meta.collections
		set name=$2, table_name=$3, compatibility_name=nullif($4,''), validation_mode=$5, record_id=$6::jsonb, updated_at = $7
		where id = $1`,
		collection.ID, collection.Name, collection.TableName, collection.CompatibilityName, collection.ValidationMode, recordIDJSON, updatedAt); err != nil {
		return fmt.Errorf("update collection metadata: %w", err)
	}
	if collection.IsSQLView() {
		if _, err := s.db.Exec(ctx, `update pgbase_meta.collection_views set sql=$2,dependencies=$3 where collection_id=$1`, collection.ID, collection.View.SQL, collection.View.Dependencies); err != nil {
			return fmt.Errorf("update SQL view metadata: %w", err)
		}
	} else if collection.View != nil {
		encoded, encodeErr := encodeViewFilter(collection.View.Filter)
		if encodeErr != nil {
			return encodeErr
		}
		if _, err := s.db.Exec(ctx, `update pgbase_meta.collection_views set source_collection_id=$2,projection=$3,filter_json=$4::jsonb,sql=null,dependencies=null where collection_id=$1`, collection.ID, collection.View.SourceCollectionID, collection.View.Projection, encoded); err != nil {
			return fmt.Errorf("update declarative view metadata: %w", err)
		}
	}
	var hasCompoundIndexes bool
	if err := s.db.QueryRow(ctx, `select to_regclass('pgbase_meta.compound_indexes') is not null`).Scan(&hasCompoundIndexes); err != nil {
		return err
	}
	if hasCompoundIndexes {
		if _, err := s.db.Exec(ctx, `delete from pgbase_meta.compound_indexes where collection_id = $1`, collection.ID); err != nil {
			return fmt.Errorf("clear compound index metadata: %w", err)
		}
	}
	if err := s.renameFieldReferences(ctx, collection); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `delete from pgbase_meta.collection_indexes where collection_id=$1`, collection.ID); err != nil {
		return fmt.Errorf("clear field indexes: %w", err)
	}
	if _, err := s.db.Exec(ctx, `delete from pgbase_meta.field_relations where source_collection_id=$1`, collection.ID); err != nil {
		return fmt.Errorf("clear field relations: %w", err)
	}
	retained := make([]uuid.UUID, len(collection.Fields))
	for i, field := range collection.Fields {
		retained[i] = field.ID
	}
	if _, err := s.db.Exec(ctx, `delete from pgbase_meta.fields where collection_id=$1 and not(id=any($2::uuid[]))`, collection.ID, retained); err != nil {
		return fmt.Errorf("delete removed field metadata: %w", err)
	}
	if len(retained) > 0 {
		if _, err := s.db.Exec(ctx, `update pgbase_meta.fields set ordinal=ordinal+2000 where collection_id=$1 and id=any($2::uuid[])`, collection.ID, retained); err != nil {
			return fmt.Errorf("stage field ordinals: %w", err)
		}
	}
	return s.insertFieldMetadata(ctx, collection, definition, updatedAt)
}

func (s *Store) renameFieldReferences(ctx context.Context, collection Collection) error {
	renamed := map[uuid.UUID]string{}
	for _, field := range collection.Fields {
		var oldName string
		err := s.db.QueryRow(ctx, `select name from pgbase_meta.fields where id=$1 and collection_id=$2`, field.ID, collection.ID).Scan(&oldName)
		if errors.Is(err, pgx.ErrNoRows) || oldName == field.Name {
			continue
		}
		if err != nil {
			return fmt.Errorf("read prior field name: %w", err)
		}
		if _, err = s.db.Exec(ctx, `update pgbase_meta.collection_views set projection=array(select case when value=$2 then $3 else value end from unnest(projection) value), filter_json=case when filter_json is null then null else pgbase_meta.rename_field_references(filter_json,$2,$3) end where source_collection_id=$1`, collection.ID, oldName, field.Name); err != nil {
			return fmt.Errorf("rename view references: %w", err)
		}
		if _, err = s.db.Exec(ctx, `update pgbase_meta.fields set name=$3 where name=$2 and collection_id in(select collection_id from pgbase_meta.collection_views where source_collection_id=$1)`, collection.ID, oldName, field.Name); err != nil {
			return fmt.Errorf("rename view fields: %w", err)
		}
		renamed[field.ID] = field.Name
		var hasFiles bool
		if err = s.db.QueryRow(ctx, `select to_regclass('pgbase_meta.record_files') is not null`).Scan(&hasFiles); err != nil {
			return err
		}
		if hasFiles {
			if _, err = s.db.Exec(ctx, `update pgbase_meta.record_files set field_name=$3 where collection_id=$1 and field_name=$2`, collection.ID, oldName, field.Name); err != nil {
				return fmt.Errorf("rename file references: %w", err)
			}
		}
	}
	if len(renamed) == 0 {
		return nil
	}
	// Rules reach a field from this collection, through relation paths and
	// back-relations, and from other collections' @collection. paths, with
	// modifiers and in their stored expression text, so they are rewritten by
	// resolving each path rather than by name.
	return s.renameRuleFieldReferences(ctx, renamed)
}

func (s *Store) DeleteCollection(ctx context.Context, collectionID uuid.UUID) error {
	// A service credential outlives any one collection, but a scope cannot.
	// This runs inside the schema apply transaction, after the table DDL and
	// while the schema advisory lock is held, so authorization either observes
	// the collection and its scope or neither of them.
	var hasServiceTokenScopes bool
	if err := s.db.QueryRow(ctx, `select to_regclass('pgbase_meta.service_token_scopes') is not null`).Scan(&hasServiceTokenScopes); err != nil {
		return fmt.Errorf("check collection service token scopes: %w", err)
	}
	if hasServiceTokenScopes {
		if _, err := s.db.Exec(ctx, `delete from pgbase_meta.service_token_scopes where collection_id = $1`, collectionID); err != nil {
			return fmt.Errorf("delete collection service token scopes: %w", err)
		}
	}
	if _, err := s.db.Exec(ctx, `delete from pgbase_meta.collections where id = $1`, collectionID); err != nil {
		return fmt.Errorf("delete collection metadata: %w", err)
	}
	return nil
}

func (s *Store) insertMembershipMetadata(ctx context.Context, collectionID uuid.UUID, createdAt time.Time) error {
	var capabilityTable, counterTable, backfillTable bool
	if err := s.db.QueryRow(ctx, `select
		to_regclass('pgbase_meta.record_membership_capability') is not null,
		to_regclass('pgbase_meta.collection_creation_counters') is not null,
		to_regclass('pgbase_meta.record_membership_backfills') is not null`).Scan(
		&capabilityTable, &counterTable, &backfillTable,
	); err != nil {
		return fmt.Errorf("inspect record membership metadata: %w", err)
	}
	if !capabilityTable && !counterTable && !backfillTable {
		return nil
	}
	if !capabilityTable || !counterTable || !backfillTable {
		return errCatalogIntegrity
	}
	var state string
	var generation int64
	if err := s.db.QueryRow(ctx, `select state, generation
		from pgbase_meta.record_membership_capability where singleton for share`).Scan(&state, &generation); err != nil {
		return fmt.Errorf("read record membership capability: %w", err)
	}
	backfillState := "off"
	var cutoverCount, validatedCount, completedAt any
	switch state {
	case "off":
		if generation != 0 {
			return errCatalogIntegrity
		}
	case "dual_write", "ready":
		if generation < 1 {
			return errCatalogIntegrity
		}
		backfillState = "ready"
		cutoverCount = int64(0)
		validatedCount = int64(0)
		completedAt = createdAt
	default:
		return errCatalogIntegrity
	}
	if _, err := s.db.Exec(ctx, `insert into pgbase_meta.collection_creation_counters
		(collection_id, generation, last_ordinal, updated_at) values ($1, $2, 0, $3)`,
		collectionID, generation, createdAt); err != nil {
		return fmt.Errorf("insert record creation counter: %w", err)
	}
	if _, err := s.db.Exec(ctx, `insert into pgbase_meta.record_membership_backfills
		(collection_id, generation, state, cutover_count,
		 cutover_last_created_at, cutover_last_record_id,
		 checkpoint_created_at, checkpoint_record_id, last_assigned_ordinal,
		 validated_base_count, validated_sidecar_count, updated_at, completed_at)
		values ($1, $2, $3, $4, null, null, null, null, 0, $5, $5, $6, $7)`,
		collectionID, generation, backfillState, cutoverCount, validatedCount, createdAt, completedAt); err != nil {
		return fmt.Errorf("insert record membership backfill: %w", err)
	}
	return nil
}

func (s *Store) insertFieldMetadata(ctx context.Context, collection Collection, definition PlannedCollection, createdAt time.Time) error {
	if len(collection.Fields) != len(definition.Fields) {
		return fmt.Errorf("insert field metadata: invalid definition")
	}
	for index, plannedField := range definition.Fields {
		field := collection.Fields[index]
		if field.Name != plannedField.Name || field.Type != plannedField.Type || field.Ordinal != plannedField.Ordinal {
			return fmt.Errorf("insert field metadata: invalid definition")
		}
		var defaultJSON any
		optionsJSON, err := json.Marshal(plannedField.Options)
		if err != nil {
			return fmt.Errorf("encode field options: %w", err)
		}
		if len(plannedField.Default) != 0 {
			defaultJSON = string(plannedField.Default)
		}
		if _, err := s.db.Exec(ctx, `insert into pgbase_meta.fields
			(id, collection_id, name, column_name, field_type, required, is_unique, is_indexed,
			 has_default, default_json, ordinal, created_at, options_json, hidden, presentable, help, system)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12, $13::jsonb, $14, $15, $16, $17)
			on conflict(id) do update set name=excluded.name,column_name=excluded.column_name,field_type=excluded.field_type,required=excluded.required,is_unique=excluded.is_unique,is_indexed=excluded.is_indexed,has_default=excluded.has_default,default_json=excluded.default_json,ordinal=excluded.ordinal,options_json=excluded.options_json,hidden=excluded.hidden,presentable=excluded.presentable,help=excluded.help,system=excluded.system`,
			field.ID, collection.ID, field.Name, field.ColumnName, field.Type,
			field.Required, field.Unique, field.Indexed, len(plannedField.Default) != 0,
			defaultJSON, field.Ordinal, createdAt, string(optionsJSON), plannedField.Hidden, plannedField.Presentable, plannedField.Help, plannedField.System); err != nil {
			return fmt.Errorf("insert field metadata: %w", err)
		}
	}

	for index, plannedField := range definition.Fields {
		field := collection.Fields[index]
		if field.Type == TypeRelation {
			if plannedField.Relation == nil || len(plannedField.Default) != 0 || len(field.Default) != 0 {
				return fmt.Errorf("insert relation metadata: invalid definition")
			}
			spec, err := ResolvePlannedRelation("field", *plannedField.Relation, collection.ID)
			if err != nil {
				return fmt.Errorf("insert relation metadata: %w", err)
			}
			if !relationFieldMatchesSpec(field, *spec) {
				return fmt.Errorf("insert relation metadata: invalid definition")
			}
			if err := ValidateRelationSpec("field", *spec); err != nil {
				return fmt.Errorf("insert relation metadata: %w", err)
			}
			if _, err := s.db.Exec(ctx, `insert into pgbase_meta.field_relations
				(field_id, source_collection_id, target_collection_id, cardinality,
				 min_select, max_select, on_delete, value_codec_version, storage_kind,
				 storage_name, created_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				field.ID,
				collection.ID,
				spec.TargetCollectionID,
				spec.Cardinality,
				spec.MinSelect,
				spec.MaxSelect,
				spec.OnDelete,
				spec.ValueCodecVersion,
				spec.Storage.Kind,
				spec.Storage.Name,
				createdAt,
			); err != nil {
				return fmt.Errorf("insert relation metadata: %w", err)
			}
			continue
		}
		if plannedField.Relation != nil {
			return fmt.Errorf("insert field metadata: invalid definition")
		}
		if !field.Unique && !field.Indexed {
			continue
		}
		indexID, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate collection index ID: %w", err)
		}
		if _, err := s.db.Exec(ctx, `insert into pgbase_meta.collection_indexes
			(id, collection_id, field_id, index_name, is_unique, created_at)
			values ($1, $2, $3, $4, $5, $6)`,
			indexID, collection.ID, field.ID, indexName(collection.Name, field.Name), field.Unique, createdAt); err != nil {
			return fmt.Errorf("insert collection index metadata: %w", err)
		}
	}
	fieldIDs := make(map[string]uuid.UUID, len(collection.Fields))
	for _, field := range collection.Fields {
		fieldIDs[field.Name] = field.ID
	}
	indexMetadata := make(map[string]Index, len(collection.Indexes))
	for _, index := range collection.Indexes {
		indexMetadata[index.Name] = index
	}
	if len(indexMetadata) != len(definition.Indexes) {
		return errCatalogIntegrity
	}
	for _, planned := range definition.Indexes {
		stored, ok := indexMetadata[planned.Name]
		if !ok || stored.ID == uuid.Nil || stored.IndexName != compoundIndexName(collection.Name, planned.Name) || !sameIndexDefinition(stored, planned) {
			return errCatalogIntegrity
		}
		indexID := stored.ID
		spec := storedIndexSpec{IndexInput: IndexInput{Name: planned.Name, Unique: planned.Unique, Keys: append([]IndexKeyInput(nil), planned.Keys...), Where: planned.Where, RawSQL: planned.RawSQL}, Dependencies: append([]string(nil), planned.Fields...)}
		if len(spec.Keys) == 0 && spec.RawSQL == "" {
			spec.Fields = append([]string(nil), planned.Fields...)
			spec.Dependencies = nil
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, `insert into pgbase_meta.compound_indexes(id,collection_id,name,index_name,is_unique,spec,created_at) values($1,$2,$3,$4,$5,$6::jsonb,$7)`, indexID, collection.ID, planned.Name, compoundIndexName(collection.Name, planned.Name), planned.Unique, raw, createdAt); err != nil {
			return fmt.Errorf("insert compound index metadata: %w", err)
		}
		for ordinal, name := range appendUniqueStrings(nil, planned.Fields...) {
			fieldID, ok := fieldIDs[name]
			if !ok {
				return errCatalogIntegrity
			}
			if _, err := s.db.Exec(ctx, `insert into pgbase_meta.compound_index_fields(index_id,field_id,ordinal) values($1,$2,$3)`, indexID, fieldID, ordinal); err != nil {
				return fmt.Errorf("insert compound index field: %w", err)
			}
		}
	}
	return nil
}

func relationFieldMatchesSpec(field Field, spec RelationSpec) bool {
	if field.Required != (spec.MinSelect > 0) || len(field.Default) != 0 || !field.Indexed {
		return false
	}
	return spec.Cardinality != RelationMultiple || !field.Unique
}

func (s *Store) InsertMigration(ctx context.Context, version int64, operationID uuid.UUID, plan Plan, checksum []byte, administratorID uuid.UUID, appliedAt time.Time, executionMS int64) error {
	planJSON, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("marshal schema migration plan: %w", err)
	}
	if _, err := s.db.Exec(ctx, `insert into pgbase_meta.schema_migrations
		(version, operation_id, operation, checksum, plan_json, sql_statements, applied_by, applied_at, execution_ms)
		values ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9)`,
		version, operationID, plan.Operation, checksum, string(planJSON), plan.Statements,
		administratorID, appliedAt, executionMS); err != nil {
		return fmt.Errorf("insert schema migration audit: %w", err)
	}
	return nil
}

func (s *Store) IncrementVersion(ctx context.Context) (int64, error) {
	var version int64
	if err := s.db.QueryRow(ctx, `update pgbase_meta.schema_state
		set version = version + 1, updated_at = current_timestamp
		where singleton returning version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("increment schema version: %w", err)
	}
	return version, nil
}
