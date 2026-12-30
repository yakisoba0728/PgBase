package recordidentity

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type identityKey struct{ collection, record uuid.UUID }

type projectionIdentity struct {
	key     identityKey
	literal string
	text    bool
}

type projectionShape uint8

const (
	projectScalar projectionShape = iota
	projectStrings
	projectArray
)

type projectionChange struct {
	record map[string]any
	field  string
	shape  projectionShape
	values []projectionIdentity
}

// A projection keeps only the collection metadata it reads. Relations are
// bound once per collection and shared by all rows in this response.
type projectionCollection struct {
	id, scope uuid.UUID
	text      bool
	fields    []schema.Field
	relations []projectionRelation
	targets   map[string]*projectionCollection
}

type projectionRelation struct {
	name   string
	target *projectionCollection
}

func projectionSource(collection schema.Collection) *projectionCollection {
	return &projectionCollection{
		id: collection.ID, scope: identityCollectionID(collection),
		text: collection.RecordID.Kind == schema.RecordIDText, fields: collection.Fields,
	}
}

type identityProjection struct {
	catalog        schema.Catalog
	collections    map[uuid.UUID]*projectionCollection
	reverseExpands map[uuid.UUID]map[string]uuid.UUID
	identities     map[identityKey]string
	changes        []projectionChange
}

// Project resolves the IDs of hydrated records before changing any response.
// Captured assignments also allow the same expanded map to appear more than once.
func (s *Service) Project(ctx context.Context, db DB, catalog schema.Catalog, collection schema.Collection, records ...map[string]any) error {
	_, err := s.ProjectWire(ctx, db, catalog, collection, records...)
	return err
}

// ProjectWire reports whether public text identities could affect the JSON size.
func (s *Service) ProjectWire(ctx context.Context, db DB, catalog schema.Catalog, collection schema.Collection, records ...map[string]any) (bool, error) {
	plan := identityProjection{
		catalog:     catalog,
		collections: make(map[uuid.UUID]*projectionCollection),
		identities:  make(map[identityKey]string),
	}
	// The caller may supply a narrower root projection than the catalog.
	root := projectionSource(collection)
	for _, record := range records {
		if err := plan.collectRecord(root, record); err != nil {
			return false, err
		}
	}
	if err := plan.resolve(ctx, db); err != nil {
		return false, err
	}
	plan.apply()
	return len(plan.identities) != 0, nil
}

// Apply only after the entire batch resolves, so a shared expanded record is
// never parsed again after its UUID has been replaced with a public string.
func (p *identityProjection) apply() {
	value := func(id projectionIdentity) string {
		if id.text {
			return p.identities[id.key]
		}
		return id.literal
	}
	for _, change := range p.changes {
		switch change.shape {
		case projectScalar:
			change.record[change.field] = value(change.values[0])
		case projectStrings:
			values := make([]string, len(change.values))
			for i, id := range change.values {
				values[i] = value(id)
			}
			change.record[change.field] = values
		case projectArray:
			values := make([]any, len(change.values))
			for i, id := range change.values {
				values[i] = value(id)
			}
			change.record[change.field] = values
		}
	}
}

func (p *identityProjection) identity(collection *projectionCollection, id uuid.UUID) projectionIdentity {
	if !collection.text {
		return projectionIdentity{literal: id.String()}
	}
	key := identityKey{collection.scope, id}
	p.identities[key] = ""
	return projectionIdentity{key: key, text: true}
}

func (p *identityProjection) collection(id uuid.UUID) *projectionCollection {
	if target, ok := p.collections[id]; ok {
		return target
	}
	collection, ok := p.catalog.CollectionByID(id)
	if !ok {
		return nil
	}
	target := projectionSource(collection)
	p.collections[id] = target
	return target
}

func (p *identityProjection) relations(source *projectionCollection) []projectionRelation {
	if source.relations == nil {
		source.relations = []projectionRelation{}
		for index := range source.fields {
			field := &source.fields[index]
			if field.Relation != nil {
				source.relations = append(source.relations, projectionRelation{
					name: field.Name, target: p.collection(field.Relation.TargetCollectionID),
				})
			}
		}
	}
	return source.relations
}

func (p *identityProjection) collectRecord(source *projectionCollection, record map[string]any) error {
	if record == nil {
		return nil
	}
	p.collectScalar(source, record, "id", record["id"])
	for _, field := range p.relations(source) {
		if field.target == nil {
			return fmt.Errorf("project relation %s: missing target collection", field.name)
		}
		if value, present := record[field.name]; present {
			if err := p.collectRelation(field.target, record, field.name, value); err != nil {
				return err
			}
		}
	}
	expands, _ := record["expand"].(map[string]any)
	for name, expanded := range expands {
		if target := p.expandTarget(source, name); target != nil {
			if err := p.collectExpanded(target, expanded); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *identityProjection) collectExpanded(target *projectionCollection, expanded any) error {
	switch children := expanded.(type) {
	case map[string]any:
		return p.collectRecord(target, children)
	case []map[string]any:
		for _, child := range children {
			if err := p.collectRecord(target, child); err != nil {
				return err
			}
		}
	case []any:
		for _, raw := range children {
			child, _ := raw.(map[string]any)
			if err := p.collectRecord(target, child); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *identityProjection) expandTarget(source *projectionCollection, name string) *projectionCollection {
	// Build the reverse index only for names with the reverse separator.
	// A reverse name has precedence if a field carries the same spelling.
	if strings.Contains(name, "_via_") {
		if p.reverseExpands == nil {
			p.reverseExpands = reverseExpansionIDs(p.catalog)
		}
		if id, found := p.reverseExpands[source.id][name]; found {
			return p.collection(id)
		}
	}
	if source.targets == nil {
		source.targets = make(map[string]*projectionCollection, len(source.relations))
		for _, field := range source.relations {
			source.targets[field.name] = field.target
		}
	}
	return source.targets[name]
}

func reverseExpansionIDs(catalog schema.Catalog) map[uuid.UUID]map[string]uuid.UUID {
	reverse := make(map[uuid.UUID]map[string]uuid.UUID)
	for _, source := range catalog.Collections {
		for index := range source.Fields {
			field := &source.Fields[index]
			if field.Relation == nil {
				continue
			}
			targetID := field.Relation.TargetCollectionID
			if reverse[targetID] == nil {
				reverse[targetID] = make(map[string]uuid.UUID)
			}
			reverse[targetID][source.Name+"_via_"+field.Name] = source.ID
		}
	}
	return reverse
}

func (p *identityProjection) collectScalar(target *projectionCollection, record map[string]any, field string, value any) {
	if id, ok := stringUUID(value); ok {
		p.changes = append(p.changes, projectionChange{
			record: record, field: field, shape: projectScalar, values: []projectionIdentity{p.identity(target, id)},
		})
	}
}

func (p *identityProjection) collectRelation(target *projectionCollection, record map[string]any, field string, value any) error {
	change := projectionChange{record: record, field: field}
	switch ids := value.(type) {
	case string:
		p.collectScalar(target, record, field, ids)
		return nil
	case []string:
		// Typed relation slices come from storage and contain UUIDs only.
		change.shape = projectStrings
		change.values = make([]projectionIdentity, len(ids))
		for i, raw := range ids {
			id, ok := stringUUID(raw)
			if !ok {
				return ErrInvalid
			}
			change.values[i] = p.identity(target, id)
		}
	case []any:
		// JSON arrays can also carry already projected string literals.
		change.shape = projectArray
		change.values = make([]projectionIdentity, len(ids))
		for i, raw := range ids {
			text, ok := raw.(string)
			if !ok {
				return ErrInvalid
			}
			if id, ok := stringUUID(text); ok {
				change.values[i] = p.identity(target, id)
			} else {
				change.values[i] = projectionIdentity{literal: text}
			}
		}
	default:
		return nil
	}
	p.changes = append(p.changes, change)
	return nil
}

func (p *identityProjection) resolve(ctx context.Context, db DB) error {
	if len(p.identities) == 0 {
		return nil
	}
	collections, ids := make([]uuid.UUID, 0, len(p.identities)), make([]uuid.UUID, 0, len(p.identities))
	for key := range p.identities {
		collections, ids = append(collections, key.collection), append(ids, key.record)
	}
	rows, err := db.Query(ctx, `SELECT identity.collection_id, identity.internal_id, identity.external_id
		FROM unnest($1::uuid[], $2::uuid[]) AS input(collection_id, internal_id)
		JOIN pgbase_meta.record_identities identity
		  ON identity.collection_kind='base' AND identity.collection_id=input.collection_id AND identity.internal_id=input.internal_id`, collections, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key identityKey
		var public string
		if err := rows.Scan(&key.collection, &key.record, &public); err != nil {
			return err
		}
		p.identities[key] = public
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, public := range p.identities {
		if public == "" {
			return ErrNotFound
		}
	}
	return nil
}

func stringUUID(value any) (uuid.UUID, bool) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) != text {
		return uuid.Nil, false
	}
	id, err := parsePublicUUID(text)
	return id, err == nil
}
