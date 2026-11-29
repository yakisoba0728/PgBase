//go:build integration

package query

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestGeoPointFilterSortAndCursorAgainstPostgres(t *testing.T) {
	_, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "geo_cities", Fields: []schema.FieldInput{{Name: "center", Type: schema.TypeGeoPoint, Indexed: true}}})
	cityWest, err := records.Create(ctx, "geo_cities", map[string]json.RawMessage{"center": json.RawMessage(`{"lon":-40,"lat":20}`)})
	if err != nil {
		t.Fatal(err)
	}
	cityEast, err := records.Create(ctx, "geo_cities", map[string]json.RawMessage{"center": json.RawMessage(`{"lon":40,"lat":-20}`)})
	if err != nil {
		t.Fatal(err)
	}
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "geo_records", Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText},
		{Name: "location", Type: schema.TypeGeoPoint, Indexed: true},
		{Name: "city", Type: schema.TypeRelation, Relation: &schema.RelationInput{TargetCollection: "geo_cities", Cardinality: schema.RelationSingle, MaxSelect: intPointerForQueryTest(1), OnDelete: schema.RelationRestrict}},
	}})
	ids := map[string]string{}
	for name, value := range map[string][2]string{"west": {`{"lon":-20,"lat":5}`, cityWest["id"].(string)}, "middle": {`{"lon":0,"lat":10}`, cityEast["id"].(string)}, "east": {`{"lon":30,"lat":-5}`, cityEast["id"].(string)}} {
		record, err := records.Create(ctx, "geo_records", map[string]json.RawMessage{"name": json.RawMessage(`"` + name + `"`), "location": json.RawMessage(value[0]), "city": json.RawMessage(`"` + value[1] + `"`)})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = record["id"].(string)
	}
	principal := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	filtered, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: "geo_records", Filter: "location.lat > 0", Sort: "location.lon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := recordIDs(filtered.Items); !reflect.DeepEqual(got, []string{ids["west"], ids["middle"]}) {
		t.Fatalf("filtered ids=%v", got)
	}
	related, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: "geo_records", Filter: "city.center.lat > 0", Sort: "city.center.lon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := recordIDs(related.Items); !reflect.DeepEqual(got, []string{ids["west"]}) {
		t.Fatalf("related ids=%v", got)
	}
	first, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: "geo_records", Sort: "location.lon", Limit: 1})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: "geo_records", Sort: "location.lon", Limit: 1, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if got := recordIDs(second.Items); !reflect.DeepEqual(got, []string{ids["middle"]}) {
		t.Fatalf("second ids=%v", got)
	}
}

// A root geoPoint coordinate sort is a root order: its cursors carry the
// coordinate value instead of an anchor reload, so changing the anchor row
// between pages does not invalidate the walk, and lat and lon cursors still
// cannot be interchanged.
func TestRootGeoPointSortIssuesValueCursors(t *testing.T) {
	_, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "geo_value_cursor_records", Fields: []schema.FieldInput{
		{Name: "location", Type: schema.TypeGeoPoint, Indexed: true},
	}})
	var ids []string
	for _, point := range []string{`{"lon":3,"lat":-10}`, `{"lon":2,"lat":0}`, `{"lon":1,"lat":10}`} {
		record, err := records.Create(ctx, "geo_value_cursor_records", map[string]json.RawMessage{"location": json.RawMessage(point)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record["id"].(string))
	}
	catalog, err := schemas.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	collection := catalog.Collections["geo_value_cursor_records"]
	principal := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	first, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: collection.Name, Sort: "location.lat", Limit: 1})
	if err != nil || first.NextCursor == "" || !reflect.DeepEqual(recordIDs(first.Items), ids[:1]) {
		t.Fatalf("first=%v cursor=%q err=%v", recordIDs(first.Items), first.NextCursor, err)
	}
	decoded, err := records.cursors.Decode(first.NextCursor, collection.ID, time.Time{})
	if err != nil || decoded.PrivateValues || len(decoded.Values) != 2 || string(decoded.Values[0]) != `"-10"` {
		t.Fatalf("root geo cursor = %#v, %v; want a value cursor carrying lat -10", decoded, err)
	}
	// Moving the anchor row would have failed an anchor-only cursor.
	if _, err := records.Update(ctx, collection.Name, uuid.MustParse(ids[0]), map[string]json.RawMessage{
		"location": json.RawMessage(`{"lon":3,"lat":50}`),
	}); err != nil {
		t.Fatal(err)
	}
	second, err := records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: collection.Name, Sort: "location.lat", Limit: 1, Cursor: first.NextCursor})
	if err != nil || !reflect.DeepEqual(recordIDs(second.Items), ids[1:2]) {
		t.Fatalf("second=%v err=%v", recordIDs(second.Items), err)
	}
	_, err = records.ListRelationAware(ctx, RelationListRequest{Principal: principal, Collection: collection.Name, Sort: "location.lon", Limit: 1, Cursor: first.NextCursor})
	if !IsInvalidCursor(err) {
		t.Fatalf("lat cursor continued a lon sort: %v", err)
	}
}

func intPointerForQueryTest(value int) *int { return &value }
