package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestCollectionAfterHookOwnsItsSnapshot(t *testing.T) {
	collection := schema.Collection{
		Name: "posts",
		Fields: []schema.Field{{
			Name: "tag", Default: json.RawMessage(`"hello"`),
			Options: schema.FieldOptions{AllowedValues: []string{"hello", "bye"}},
		}},
		Indexes: []schema.Index{{Fields: []string{"tag"}, Keys: []schema.IndexKeyInput{{Field: "tag"}}}},
		View:    &schema.ViewSpec{Projection: []string{"tag"}, Filter: &schema.ViewFilter{Value: json.RawMessage(`"hello"`)}},
	}
	service := &fakeSchemaService{catalog: schema.Catalog{Collections: map[string]schema.Collection{"posts": collection}}}
	registry := &lifecycle.Registry{}
	observed := 0
	_, err := registry.On("collection.request.view", lifecycle.Hook{After: func(_ context.Context, event *lifecycle.Event) {
		snapshot := event.Data.(*CollectionRequestEvent).Collection
		observed++
		snapshot.Name = "edited"
		snapshot.Fields[0].Default[1] = 'j'
		snapshot.Fields[0].Options.AllowedValues[0] = "edited"
		snapshot.Indexes[0].Fields[0] = "edited"
		snapshot.Indexes[0].Keys[0].Field = "edited"
		snapshot.View.Projection[0] = "edited"
		snapshot.View.Filter.Value[1] = 'j'
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, hooks := range []*lifecycle.Registry{registry, nil} {
		request := httptest.NewRequest(http.MethodGet, "/api/admin/collections/posts", nil)
		request.SetPathValue("collection", "posts")
		response := httptest.NewRecorder()
		schemaEndpoints{service: service, hooks: hooks}.collection(response, request)
		body := response.Body.String()
		if response.Code != http.StatusOK || strings.Contains(body, "edited") || strings.Contains(body, "jello") || !strings.Contains(body, "hello") {
			t.Fatalf("status=%d body=%s", response.Code, body)
		}
	}
	if observed != 1 {
		t.Fatalf("hook calls = %d", observed)
	}
}

func TestCatalogPageUsesStableTiesAcrossFiltersAndPages(t *testing.T) {
	catalog := schema.Catalog{Collections: map[string]schema.Collection{
		"z": {Name: "z", System: true}, "a": {Name: "a", System: true},
		"b":        {Name: "b", System: true, ID: uuid.MustParse("00000000-0000-0000-0000-000000000002")},
		"c":        {Name: "c", System: true, ID: uuid.MustParse("00000000-0000-0000-0000-000000000001")},
		"filtered": {Name: "filtered"},
	}}
	for _, test := range []struct {
		sort string
		want []string
	}{
		{"fieldCount", []string{"a", "z", "c", "b"}},
		{"-fieldCount", []string{"z", "a", "c", "b"}},
	} {
		var names []string
		for _, page := range []string{"1", "2", "3"} {
			values := url.Values{"filter": {"system = true"}, "sort": {test.sort}, "page": {page}, "perPage": {"2"}}
			response := catalogPage(values, catalog)
			if response == nil || response.TotalItems != 4 || response.TotalPages != 2 {
				t.Fatalf("page %s: %#v", page, response)
			}
			for _, item := range response.Items {
				names = append(names, item.Name)
			}
		}
		if !slices.Equal(names, test.want) {
			t.Fatalf("sort %s: %v, want %v", test.sort, names, test.want)
		}
	}
}

type failingCatalog struct{ *fakeSchemaService }

func (failingCatalog) Catalog(context.Context) (schema.Catalog, error) {
	panic("catalog failure")
}

func TestCatalogServicePanicCompletesRequestHookOnce(t *testing.T) {
	registry := &lifecycle.Registry{}
	var failures []error
	_, err := registry.On("collection.request.list", lifecycle.Hook{After: func(_ context.Context, event *lifecycle.Event) {
		failures = append(failures, event.Err)
	}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := schemaEndpoints{service: failingCatalog{}, hooks: registry}
	defer func() {
		if recovered := recover(); recovered != "catalog failure" {
			t.Fatalf("unexpected panic: %v", recovered)
		}
		if len(failures) != 1 || failures[0] == nil {
			t.Fatalf("hook outcomes: %v", failures)
		}
	}()
	endpoint.catalog(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/admin/collections", nil))
}
