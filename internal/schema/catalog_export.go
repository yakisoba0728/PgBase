package schema

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Both export formats describe the same logical catalog. Resolve references
// once per snapshot, keeping physical table names and IDs out of the document.
type catalogExport struct {
	collections []Collection
	names       map[uuid.UUID]string
}

func (s *Store) loadCatalogExport(ctx context.Context) (catalogExport, error) {
	version, err := s.SchemaVersion(ctx)
	if err != nil {
		return catalogExport{}, err
	}
	catalog, err := s.ReadCatalog(ctx, version)
	if err != nil {
		return catalogExport{}, err
	}
	return newCatalogExport(catalog), nil
}

func newCatalogExport(catalog Catalog) catalogExport {
	export := catalogExport{
		collections: make([]Collection, 0, len(catalog.Collections)),
		names:       make(map[uuid.UUID]string, len(catalog.Collections)),
	}
	for _, collection := range catalog.Collections {
		export.collections = append(export.collections, collection)
		export.names[collection.ID] = collection.Name
	}
	sort.Slice(export.collections, func(i, j int) bool {
		return export.collections[i].Name < export.collections[j].Name
	})
	return export
}

func (e catalogExport) documentCollection(c Collection) (SchemaDocumentCollection, error) {
	item := SchemaDocumentCollection{
		Name: c.Name, CompatibilityName: c.CompatibilityName, Type: c.Type,
		System: c.System, ValidationMode: c.ValidationMode,
		Rules: json.RawMessage(`{"list":{"op":"owner"},"view":{"op":"owner"},"create":{"op":"owner"},"update":{"op":"owner"},"delete":{"op":"owner"}}`),
	}
	if c.RecordID.Kind == RecordIDText {
		policy := c.RecordID
		item.RecordID = &policy
	}
	for _, field := range c.Fields {
		input := logicalField(field)
		if relation := field.Relation; relation != nil {
			target, found := e.names[relation.TargetCollectionID]
			if !found {
				return SchemaDocumentCollection{}, ErrCatalogInvalid
			}
			input.Relation = relationInput(relation, target)
		}
		item.Fields = append(item.Fields, input)
	}
	for _, index := range c.Indexes {
		item.Indexes = append(item.Indexes, indexInputFromCatalog(index))
	}
	if view := c.View; view != nil {
		item.View = &ViewInput{
			Source: view.Source, Projection: append([]string(nil), view.Projection...),
			Filter: cloneViewFilter(view.Filter), SQL: view.SQL,
		}
		for _, id := range view.Dependencies {
			if name, found := e.names[id]; found {
				item.DependsOn = append(item.DependsOn, name)
			}
		}
		if view.SQL == "" && view.Source != "" {
			item.DependsOn = append(item.DependsOn, view.Source)
		}
		sort.Strings(item.DependsOn)
	}
	return item, nil
}

// Schema exports inherit declarative-view access. Migrations also capture the
// stored policy for those views, so the caller decides when to load it.
func (s *Store) readExportPolicy(ctx context.Context, id uuid.UUID, item *SchemaDocumentCollection) error {
	if err := s.db.QueryRow(ctx, `select coalesce((select enabled from pgbase_meta.collection_access where collection_id=$1),false)`, id).Scan(&item.UserAccess); err != nil {
		return err
	}
	var rules []byte
	err := s.db.QueryRow(ctx, `select rules from pgbase_meta.collection_rules where collection_id=$1`, id).Scan(&rules)
	if err == nil {
		item.Rules = append(json.RawMessage(nil), rules...)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return nil
}

// logicalField returns independent metadata for a document or an editable
// definition. The caller supplies the identity and resolves relation targets.
func logicalField(field Field) FieldInput {
	system := field.System
	return FieldInput{
		Name: field.Name, Type: field.Type, Required: field.Required,
		Unique: field.Unique, Indexed: field.Indexed, Hidden: field.Hidden,
		Presentable: field.Presentable, Help: field.Help, System: &system,
		Default: append(json.RawMessage(nil), field.Default...), Options: cloneFieldOptionsPointer(field.Options),
	}
}

func relationInput(spec *RelationSpec, target string) *RelationInput {
	return &RelationInput{
		TargetCollection: target, Cardinality: spec.Cardinality,
		MinSelect: intPointer(spec.MinSelect), MaxSelect: intPointer(spec.MaxSelect), OnDelete: spec.OnDelete,
	}
}

func existingFieldInput(catalog Catalog, field Field) (FieldInput, error) {
	input := logicalField(field)
	id := field.ID
	input.ID = &id
	if relation := field.Relation; relation != nil {
		target, found := catalog.CollectionByID(relation.TargetCollectionID)
		if !found {
			return FieldInput{}, ErrCatalogInvalid
		}
		input.Relation = relationInput(relation, target.Name)
	}
	return input, nil
}
