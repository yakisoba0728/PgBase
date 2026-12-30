package api

import (
	"cmp"
	"errors"
	"net/http"
	neturl "net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (e schemaEndpoints) catalog(w http.ResponseWriter, r *http.Request) {
	values, queryErr := neturl.ParseQuery(r.URL.RawQuery)
	if queryErr != nil || duplicateSingleton(values, "compat", "page", "perPage", "filter", "sort") {
		writeInvalidRequest(w, r)
		return
	}
	if e.service == nil {
		writeSchemaError(w, r, errors.New("schema service is unavailable"))
		return
	}
	_, finish, hookErr := e.beginRequest(r, "list", "")
	if hookErr != nil {
		finish(hookErr)
		writeSchemaError(w, r, hookErr)
		return
	}
	var catalog schema.Catalog
	err := finishLifecycle(finish, func() error {
		var err error
		catalog, err = e.service.Catalog(r.Context())
		return err
	})
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	if values.Get("compat") != "pocketbase" {
		collections := make(map[string]collectionResponse, len(catalog.Collections))
		for name, collection := range catalog.Collections {
			collections[name] = collectionDTO(collection)
		}
		writeJSON(w, http.StatusOK, map[string]any{"version": catalog.Version, "collections": collections})
		return
	}
	page := catalogPage(values, catalog)
	if page == nil {
		writeInvalidRequest(w, r)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func pageParameter(value string, fallback int) (int, bool) {
	if value == "" {
		return fallback, true
	}
	number, err := strconv.Atoi(value)
	return number, err == nil && number > 0
}

type catalogRow struct {
	collection schema.Collection
	scalars    map[string]query.ScalarValue
}

type catalogPageResponse struct {
	Items      []collectionResponse `json:"items"`
	Page       int                  `json:"page"`
	PerPage    int                  `json:"perPage"`
	TotalItems int                  `json:"totalItems"`
	TotalPages int                  `json:"totalPages"`
}

// A nil page means a malformed compatibility query.
func catalogPage(values neturl.Values, catalog schema.Catalog) *catalogPageResponse {
	page, ok := pageParameter(values.Get("page"), 1)
	if !ok {
		return nil
	}
	perPage, ok := pageParameter(values.Get("perPage"), 30)
	if !ok || perPage > 200 {
		return nil
	}

	fields := catalogScalarFields()
	filter := strings.TrimSpace(values.Get("filter"))
	predicate, err := query.CompileScalarPredicate(filter, fields)
	if err != nil {
		return nil
	}
	sorts, err := query.ParseScalarSort(values.Get("sort"), fields)
	if err != nil {
		return nil
	}
	if len(sorts) == 0 {
		sorts = []query.SortKey{{Field: "name"}}
	}

	// Build metadata once per row. The predicate and every sort comparison
	// read the same values, including UTC timestamps and formatted UUIDs.
	items := make([]catalogRow, 0, len(catalog.Collections))
	for _, collection := range catalog.Collections {
		scalars := catalogScalarValues(collection)
		if filter == "" || predicate.Evaluate(scalars) {
			items = append(items, catalogRow{collection: collection, scalars: scalars})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		left, right := items[i].scalars, items[j].scalars
		for _, term := range sorts {
			comparison := compareCatalogScalar(fields[term.Field], left[term.Field], right[term.Field])
			if comparison == 0 {
				continue
			}
			if term.Desc {
				return comparison > 0
			}
			return comparison < 0
		}
		if left["id"].String != right["id"].String {
			return left["id"].String < right["id"].String
		}
		// Imported legacy rows can lack ids. Break their ties by name.
		if sorts[len(sorts)-1].Desc {
			return left["name"].String > right["name"].String
		}
		return left["name"].String < right["name"].String
	})

	// Bound the page before multiplying to avoid overflowing a large page number.
	total := len(items)
	start := total
	if page-1 <= total/perPage {
		start = (page - 1) * perPage
	}
	end := min(total, start+perPage)
	responses := make([]collectionResponse, 0, end-start)
	for _, item := range items[start:end] {
		responses = append(responses, collectionDTO(item.collection))
	}
	return &catalogPageResponse{
		Items: responses, Page: page, PerPage: perPage,
		TotalItems: total, TotalPages: (total + perPage - 1) / perPage,
	}
}

func catalogScalarFields() map[string]query.ScalarKind {
	return map[string]query.ScalarKind{
		"id": query.ScalarString, "name": query.ScalarString, "compatibilityName": query.ScalarString,
		"type": query.ScalarString, "system": query.ScalarBool, "validationMode": query.ScalarString,
		"tableName": query.ScalarString, "created": query.ScalarTime, "fieldCount": query.ScalarNumber, "indexCount": query.ScalarNumber,
	}
}

func catalogScalarValues(collection schema.Collection) map[string]query.ScalarValue {
	return map[string]query.ScalarValue{
		"id": {String: collection.ID.String()}, "name": {String: collection.Name}, "compatibilityName": {String: collection.CompatibilityName},
		"type": {String: string(collection.Type)}, "system": {Bool: collection.System}, "validationMode": {String: string(collection.ValidationMode)},
		"tableName": {String: collection.TableName}, "created": {Time: collection.CreatedAt.UTC()}, "fieldCount": {Number: float64(len(collection.Fields))}, "indexCount": {Number: float64(len(collection.Indexes))},
	}
}

func compareCatalogScalar(kind query.ScalarKind, left, right query.ScalarValue) int {
	switch kind {
	case query.ScalarBool:
		if left.Bool == right.Bool {
			return 0
		}
		if !left.Bool {
			return -1
		}
		return 1
	case query.ScalarNumber:
		return cmp.Compare(left.Number, right.Number)
	case query.ScalarTime:
		return left.Time.Compare(right.Time)
	default:
		return cmp.Compare(left.String, right.String)
	}
}

func (e schemaEndpoints) collection(w http.ResponseWriter, r *http.Request) {
	if e.service == nil {
		writeSchemaError(w, r, errors.New("schema service is unavailable"))
		return
	}
	catalog, err := e.service.Catalog(r.Context())
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	matched, err := resolveCollectionIdentifier(catalog, r.PathValue("collection"))
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	if e.hooks != nil {
		event, finish, hookErr := e.beginRequest(r, "view", matched.Name)
		if hookErr != nil {
			finish(hookErr)
			writeSchemaError(w, r, hookErr)
			return
		}
		snapshot := schema.CloneCollection(*matched)
		event.Collection = &snapshot
		finish(nil)
	}
	writeJSON(w, http.StatusOK, collectionDTO(*matched))
}

func resolveCollectionIdentifier(catalog schema.Catalog, key string) (*schema.Collection, error) {
	key = strings.ToLower(key)
	var matched *schema.Collection
	for _, collection := range catalog.Collections {
		if strings.ToLower(collection.Name) != key && strings.ToLower(collection.CompatibilityName) != key && strings.ToLower(collection.ID.String()) != key {
			continue
		}
		if matched != nil && matched.ID != collection.ID {
			return nil, schema.ErrConflict
		}
		candidate := collection
		matched = &candidate
	}
	if matched == nil {
		return nil, schema.ErrCollectionNotFound
	}
	return matched, nil
}
