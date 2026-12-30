package schema

import (
	"reflect"
	"strings"

	"github.com/google/uuid"
)

func validateCatalogIntegrity(catalog Catalog) error {
	_, err := indexCatalog(catalog)
	return err
}

// Validate names before following references. The same unique ID index can
// then serve every reader pinned to this version of the catalog.
func indexCatalog(catalog Catalog) (map[uuid.UUID]string, error) {
	collectionIDs := make(map[uuid.UUID]string, len(catalog.Collections))
	lookupNames := map[string]uuid.UUID{}
	for key, collection := range catalog.Collections {
		if key != collection.Name || collection.Name != collection.TableName || collection.ID == uuid.Nil || collectionIDs[collection.ID] != "" {
			return nil, ErrConflict
		}
		if err := validateName("", collection.Name); err != nil {
			return nil, ErrConflict
		}
		if collection.Type != "" && collection.Type != CollectionTypeBase && collection.Type != CollectionTypeAuth && collection.Type != CollectionTypeView {
			return nil, ErrConflict
		}
		if collection.ValidationMode != "" && collection.ValidationMode != ValidationModePostgres && collection.ValidationMode != ValidationModePocketBase {
			return nil, ErrConflict
		}
		nativeName := strings.ToLower(collection.Name)
		if owner, exists := lookupNames[nativeName]; exists && owner != collection.ID {
			return nil, ErrConflict
		}
		lookupNames[nativeName] = collection.ID
		if collection.CompatibilityName != "" {
			normalized := strings.ToLower(collection.CompatibilityName)
			if !compatibilityCollectionName.MatchString(collection.CompatibilityName) {
				return nil, ErrConflict
			}
			if owner, exists := lookupNames[normalized]; exists && owner != collection.ID {
				return nil, ErrConflict
			}
			lookupNames[normalized] = collection.ID
		}
		collectionIDs[collection.ID] = key
	}
	expectedIncoming := make(map[RelationRef]int)
	fieldIDs := make(map[uuid.UUID]bool)
	for _, collection := range catalog.Collections {
		if err := validateCatalogFields(collection, collectionIDs, fieldIDs, expectedIncoming); err != nil {
			return nil, err
		}
		if err := validateCatalogIndexes(collection); err != nil {
			return nil, err
		}
		if err := validateCatalogView(catalog, collection, collectionIDs); err != nil {
			return nil, err
		}
	}
	if err := validateIncomingRelations(catalog, collectionIDs, expectedIncoming); err != nil {
		return nil, err
	}
	return collectionIDs, nil
}

func validateCatalogFields(collection Collection, collectionIDs map[uuid.UUID]string, fieldIDs map[uuid.UUID]bool, expectedIncoming map[RelationRef]int) error {
	fieldNames := make(map[string]bool, len(collection.Fields))
	for ordinal, field := range collection.Fields {
		if field.ID == uuid.Nil || field.Ordinal != ordinal || !isSupportedType(field.Type) ||
			fieldIDs[field.ID] || fieldNames[field.Name] {
			return ErrConflict
		}
		fieldIDs[field.ID] = true
		fieldNames[field.Name] = true
		if err := validateName("", field.Name); err != nil {
			return ErrConflict
		}
		if err := validateName("", field.ColumnName); err != nil {
			return ErrConflict
		}
		if len([]rune(field.Help)) > 300 || (field.Hidden && field.Presentable) {
			return ErrConflict
		}
		options := cloneFieldOptions(field.Options)
		if err := validateFieldOptions(field.Type, &options); err != nil {
			return ErrConflict
		}
		if field.Type == TypeFile {
			if field.Unique || field.Indexed || len(field.Default) != 0 || field.Relation != nil {
				return ErrConflict
			}
			continue
		}
		if len(field.Default) != 0 {
			// Stored defaults carry the bounds of the binary that wrote
			// them, not this one. A bound added after a release must not
			// reach this check: it runs on every EnsureCurrent, so one
			// legacy column would turn into ErrConflict for every schema
			// and record operation in the database.
			if _, _, err := normalizeStoredDefault(field.Type, field.Default); err != nil {
				return ErrConflict
			}
		}
		if field.Type != TypeRelation {
			if field.Relation != nil {
				return ErrConflict
			}
			continue
		}
		if field.Relation == nil || len(field.Default) != 0 || !field.Indexed ||
			field.Required != (field.Relation.MinSelect > 0) ||
			(field.Unique && field.Relation.Cardinality != RelationSingle) {
			return ErrConflict
		}
		if err := ValidateRelationSpec("field", *field.Relation); err != nil {
			return ErrConflict
		}
		expectedStorageName := field.ColumnName
		if field.Relation.Cardinality == RelationMultiple {
			expectedStorageName = NewRelationPhysicalNames(collection.TableName, field.ColumnName).MultiTable
		}
		if field.Relation.Storage.Name != expectedStorageName {
			return ErrConflict
		}
		if collectionIDs[field.Relation.TargetCollectionID] == "" {
			return ErrConflict
		}
		expectedIncoming[RelationRef{
			SourceCollectionID: collection.ID,
			SourceFieldID:      field.ID,
			Spec:               *field.Relation,
		}]++
	}
	return nil
}

func validateCatalogIndexes(collection Collection) error {
	if len(collection.Indexes) == 0 {
		return nil
	}
	fields := plannedFieldsByName(collection.Fields)
	indexNames := make(map[string]bool, len(collection.Indexes))
	for _, index := range collection.Indexes {
		if index.ID == uuid.Nil || indexNames[index.Name] || index.IndexName != compoundIndexName(collection.Name, index.Name) {
			return ErrConflict
		}
		if err := validateName("", index.Name); err != nil {
			return ErrConflict
		}
		indexNames[index.Name] = true
		planned, _, err := normalizeIndexInput(collection.Name, indexInputFromCatalog(index), fields, "index")
		if err != nil || !sameIndexDefinition(index, planned) {
			return ErrConflict
		}
	}
	return nil
}

func validateCatalogView(catalog Catalog, collection Collection, collectionIDs map[uuid.UUID]string) error {
	if collection.View == nil {
		return nil
	}
	if len(collection.Indexes) > 0 || len(collection.Fields) > 128 {
		return ErrConflict
	}
	if collection.IsSQLView() {
		if collection.View.Source != "" || collection.View.SourceCollectionID != uuid.Nil || len(collection.View.Projection) != 0 || collection.View.Filter != nil || len(collection.View.SQL) > maximumSQLViewBytes {
			return ErrConflict
		}
		seenDependencies := map[uuid.UUID]bool{}
		for _, field := range collection.Fields {
			if field.Required || field.Unique || field.Indexed || len(field.Default) != 0 || field.Relation != nil || !reflect.DeepEqual(field.Options, FieldOptions{}) {
				return ErrConflict
			}
		}
		for _, dependency := range collection.View.Dependencies {
			if dependency == collection.ID || collectionIDs[dependency] == "" || seenDependencies[dependency] {
				return ErrConflict
			}
			seenDependencies[dependency] = true
		}
		return nil
	}
	if len(collection.View.Dependencies) != 0 {
		return ErrConflict
	}
	source, ok := catalog.Collections[collection.View.Source]
	if !ok || source.ID != collection.View.SourceCollectionID || source.IsView() || len(collection.View.Projection) != len(collection.Fields) {
		return ErrConflict
	}
	for position, name := range collection.View.Projection {
		if collection.Fields[position].Name != name {
			return ErrConflict
		}
		found := false
		for _, field := range source.Fields {
			if field.Name == name && field.Type == collection.Fields[position].Type && field.Type != TypeFile && field.Type != TypeRelation && field.Type != TypePassword {
				found = true
			}
		}
		if !found {
			return ErrConflict
		}
	}
	if collection.View.Filter != nil {
		if _, err := compileStaticViewFilter(*collection.View.Filter, source, "source", 0); err != nil {
			return ErrConflict
		}
	}
	return nil
}

func validateIncomingRelations(catalog Catalog, collectionIDs map[uuid.UUID]string, expectedIncoming map[RelationRef]int) error {
	for targetCollectionID, incoming := range catalog.Incoming {
		if collectionIDs[targetCollectionID] == "" || len(incoming) == 0 {
			return ErrConflict
		}
		for _, relation := range incoming {
			if relation.Spec.TargetCollectionID != targetCollectionID || expectedIncoming[relation] == 0 {
				return ErrConflict
			}
			expectedIncoming[relation]--
		}
	}
	for _, count := range expectedIncoming {
		if count != 0 {
			return ErrConflict
		}
	}
	return nil
}
