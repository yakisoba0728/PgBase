package schema

import (
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

const maximumCatalogWireBytes = 16 << 20

var ErrCatalogLimitExceeded = errors.New("catalog exceeds the serialized size limit")

type Catalog struct {
	Version       int64                       `json:"version"`
	Collections   map[string]Collection       `json:"collections"`
	Incoming      map[uuid.UUID][]RelationRef `json:"-"`
	namesByID     map[uuid.UUID]string
	wire          []byte
	deleteGraph   *catalogComputation
	reverseExpand *catalogComputation
}

// CollectionByID resolves only an unambiguous collection stored under its own
// name. An immutable snapshot reuses its validated index. Copies can be edited
// between calls, so they look at the current entries instead.
func (catalog Catalog) CollectionByID(id uuid.UUID) (Collection, bool) {
	if id == uuid.Nil {
		return Collection{}, false
	}
	if catalog.namesByID != nil {
		name, ok := catalog.namesByID[id]
		if !ok {
			return Collection{}, false
		}
		return catalog.Collections[name], true
	}
	var match Collection
	for name, collection := range catalog.Collections {
		if collection.ID != id || name != collection.Name {
			continue
		}
		if match.ID != uuid.Nil {
			return Collection{}, false
		}
		match = collection
	}
	return match, match.ID != uuid.Nil
}

// A compiled catalog shares lazily built metadata with every request pinned
// to the version. The consuming package owns the value's concrete type.
type catalogComputation struct {
	once  sync.Once
	value any
	err   error
}

func (cache *catalogComputation) load(c Catalog, build func(Catalog) (any, error)) (any, error) {
	if cache == nil {
		return build(c)
	}
	cache.once.Do(func() { cache.value, cache.err = build(c) })
	return cache.value, cache.err
}

// DeleteGraph shares the first delete graph built on an immutable catalog.
func (c Catalog) DeleteGraph(build func(Catalog) (any, error)) (any, error) {
	return c.deleteGraph.load(c, build)
}

// ReverseExpand shares the first reverse expansion index built on an
// immutable catalog. Caller-owned catalog copies build their own index.
func (c Catalog) ReverseExpand(build func(Catalog) (any, error)) (any, error) {
	return c.reverseExpand.load(c, build)
}

type compiledCatalog struct {
	catalog                Catalog
	expectedPhysicalSchema ExpectedPhysicalSchema
}

func compileCatalogWithLimit(source Catalog, wireLimit int) (*compiledCatalog, error) {
	immutable := cloneCatalog(source)
	namesByID, err := indexCatalog(immutable)
	if err != nil {
		return nil, err
	}
	for name, collection := range immutable.Collections {
		collection.CreatedAt = collection.CreatedAt.UTC()
		immutable.Collections[name] = collection
	}
	wire, err := marshalCatalog(immutable)
	if err != nil {
		return nil, err
	}
	if len(wire) > wireLimit {
		return nil, ErrCatalogLimitExceeded
	}
	expectedPhysicalSchema, err := compileExpectedPhysicalSchema(immutable)
	if err != nil {
		return nil, err
	}
	immutable.namesByID = namesByID
	immutable.wire = wire
	immutable.deleteGraph = &catalogComputation{}
	immutable.reverseExpand = &catalogComputation{}
	return &compiledCatalog{catalog: immutable, expectedPhysicalSchema: expectedPhysicalSchema}, nil
}

func projectCatalog(catalog Catalog, change Change, plan Plan) (Catalog, error) {
	next := cloneCatalog(catalog)
	next.Version = catalog.Version + 1
	switch change.kind {
	case changeCreate:
		collection, err := newCollectionMetadata(plan.Definition)
		if err != nil {
			return Catalog{}, err
		}
		collection.CreatedAt = time.Date(9999, time.December, 31, 23, 59, 59, 999999999, time.UTC)
		next.Collections[collection.Name] = collection
	case changeUpdate:
		current, ok := collectionForUpdate(next, change.update)
		if !ok {
			return Catalog{}, ErrCollectionNotFound
		}
		fields, err := updatedFieldMetadata(current.ID, current.Fields, plan.Definition)
		if err != nil {
			return Catalog{}, err
		}
		renames := map[string]string{}
		oldByID := map[uuid.UUID]string{}
		for _, field := range current.Fields {
			oldByID[field.ID] = field.Name
		}
		for _, field := range fields {
			if old := oldByID[field.ID]; old != "" && old != field.Name {
				renames[old] = field.Name
			}
		}
		current.Fields = fields
		current.CompatibilityName, current.Type, current.System, current.ValidationMode, current.RecordID = plan.Definition.CompatibilityName, plan.Definition.Type, plan.Definition.System, plan.Definition.ValidationMode, plan.Definition.RecordID
		indexes, err := updatedIndexMetadata(plan.Definition.Name, current.Indexes, plan.Definition)
		if err != nil {
			return Catalog{}, err
		}
		current.Indexes = indexes
		if plan.Definition.View != nil {
			current.View = resolvedViewSpec(plan.Definition.View)
		}
		oldName := current.Name
		current.Name, current.TableName = plan.Definition.Name, plan.Definition.TableName
		delete(next.Collections, oldName)
		next.Collections[current.Name] = current
		for name, dependent := range next.Collections {
			if dependent.View == nil || dependent.View.SourceCollectionID != current.ID {
				continue
			}
			dependent.View.Source = current.Name
			for i, value := range dependent.View.Projection {
				if renamed := renames[value]; renamed != "" {
					dependent.View.Projection[i] = renamed
				}
			}
			renameViewFilterFields(dependent.View.Filter, renames)
			for i, field := range dependent.Fields {
				if renamed := renames[field.Name]; renamed != "" {
					dependent.Fields[i].Name = renamed
				}
			}
			next.Collections[name] = dependent
		}
	case changeDelete:
		if _, ok := next.Collections[change.deleteName]; !ok {
			return Catalog{}, ErrCollectionNotFound
		}
		delete(next.Collections, change.deleteName)
	default:
		return Catalog{}, ErrConflict
	}
	next.Incoming = buildIncomingIndex(next.Collections)
	return next, nil
}

func renameViewFilterFields(filter *ViewFilter, renames map[string]string) {
	if filter == nil {
		return
	}
	if renamed := renames[filter.Field]; renamed != "" {
		filter.Field = renamed
	}
	for i := range filter.Args {
		renameViewFilterFields(&filter.Args[i], renames)
	}
}

func buildIncomingIndex(collections map[string]Collection) map[uuid.UUID][]RelationRef {
	incoming := make(map[uuid.UUID][]RelationRef)
	for _, collection := range collections {
		for _, field := range collection.Fields {
			if field.Relation == nil {
				continue
			}
			ref := RelationRef{
				SourceCollectionID: collection.ID,
				SourceFieldID:      field.ID,
				Spec:               *field.Relation,
			}
			incoming[field.Relation.TargetCollectionID] = append(incoming[field.Relation.TargetCollectionID], ref)
		}
	}
	for targetID := range incoming {
		sort.Slice(incoming[targetID], func(i, j int) bool {
			left, right := incoming[targetID][i], incoming[targetID][j]
			if left.SourceCollectionID != right.SourceCollectionID {
				return left.SourceCollectionID.String() < right.SourceCollectionID.String()
			}
			return left.SourceFieldID.String() < right.SourceFieldID.String()
		})
	}
	return incoming
}

func (catalog Catalog) MarshalJSON() ([]byte, error) {
	if catalog.wire != nil {
		return append([]byte(nil), catalog.wire...), nil
	}
	return marshalCatalog(catalog)
}

func marshalCatalog(catalog Catalog) ([]byte, error) {
	collections := catalog.Collections
	if collections == nil {
		collections = map[string]Collection{}
	}
	return json.Marshal(struct {
		Version     int64                 `json:"version"`
		Collections map[string]Collection `json:"collections"`
	}{Version: catalog.Version, Collections: collections})
}

// Caller-owned copies must not reuse the serialized snapshot or its lookup indexes.
func cloneCatalog(source Catalog) Catalog {
	clone := Catalog{
		Version:     source.Version,
		Collections: make(map[string]Collection, len(source.Collections)),
		Incoming:    make(map[uuid.UUID][]RelationRef, len(source.Incoming)),
	}
	for name, collection := range source.Collections {
		clone.Collections[name] = CloneCollection(collection)
	}
	for targetCollectionID, incoming := range source.Incoming {
		clone.Incoming[targetCollectionID] = append([]RelationRef(nil), incoming...)
	}
	return clone
}

// CloneCollection detaches fields, indexes and view data from the shared catalog
// before handing them to a planner or an application hook.
func CloneCollection(collection Collection) Collection {
	collection.Fields = append([]Field(nil), collection.Fields...)
	for index := range collection.Fields {
		collection.Fields[index].Default = append([]byte(nil), collection.Fields[index].Default...)
		collection.Fields[index].Relation = clonePointer(collection.Fields[index].Relation)
		collection.Fields[index].Options = cloneFieldOptions(collection.Fields[index].Options)
	}
	collection.Indexes = append([]Index(nil), collection.Indexes...)
	for index := range collection.Indexes {
		collection.Indexes[index].Fields = append([]string(nil), collection.Indexes[index].Fields...)
		collection.Indexes[index].Keys = append([]IndexKeyInput(nil), collection.Indexes[index].Keys...)
	}
	if collection.View != nil {
		view := *collection.View
		view.Projection = append([]string(nil), collection.View.Projection...)
		view.Filter = cloneViewFilter(collection.View.Filter)
		view.Dependencies = append([]uuid.UUID(nil), collection.View.Dependencies...)
		collection.View = &view
	}
	return collection
}
