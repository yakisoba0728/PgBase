package recordidentity

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type failedProjectionDB struct {
	DB
	err error
}

func (db failedProjectionDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, db.err
}

func TestProjectionFailureLeavesEveryInputUnchanged(t *testing.T) {
	source := schema.Collection{ID: uuid.New(), Name: "source", RecordID: schema.RecordIDPolicy{Kind: schema.RecordIDText}}
	target := schema.Collection{ID: uuid.New(), Name: "target", RecordID: source.RecordID}
	source.Fields = []schema.Field{{Name: "targets", Relation: &schema.RelationSpec{TargetCollectionID: target.ID}}}
	catalog := schema.Catalog{Collections: map[string]schema.Collection{source.Name: source, target.Name: target}}
	sentinel := errors.New("identity query failed")
	for _, malformed := range []bool{false, true} {
		record := map[string]any{"id": strings.ToUpper(uuid.NewString()), "targets": []any{uuid.NewString()}}
		if malformed {
			record["targets"] = []any{uuid.NewString(), 12}
		}
		before, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		err = New(nil).Project(context.Background(), failedProjectionDB{err: sentinel}, catalog, source, record)
		if malformed && !errors.Is(err, ErrInvalid) || !malformed && !errors.Is(err, sentinel) {
			t.Fatalf("malformed=%t: error=%v", malformed, err)
		}
		after, err := json.Marshal(record)
		if err != nil || string(after) != string(before) {
			t.Fatalf("failed projection mutated input: before=%s after=%s err=%v", before, after, err)
		}
	}
}

type projectedIDRows struct {
	pgx.Rows
	known         map[identityKey]string
	keys          []identityKey
	queries, read int
	closed        bool
	err           error
}

func (r *projectedIDRows) Next() bool {
	if r.read == len(r.keys) {
		return false
	}
	r.read++
	return true
}

func (r *projectedIDRows) Scan(dest ...any) error {
	key := r.keys[r.read-1]
	*dest[0].(*uuid.UUID), *dest[1].(*uuid.UUID), *dest[2].(*string) = key.collection, key.record, r.known[key]
	return nil
}

func (r *projectedIDRows) Close()     { r.closed = true }
func (r *projectedIDRows) Err() error { return r.err }

type projectedIDDB struct {
	DB
	rows      *projectedIDRows
	requested []identityKey
}

func (db *projectedIDDB) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	db.rows.queries++
	collections, ids := args[0].([]uuid.UUID), args[1].([]uuid.UUID)
	for index, collection := range collections {
		key := identityKey{collection, ids[index]}
		db.requested = append(db.requested, key)
		if _, ok := db.rows.known[key]; ok {
			db.rows.keys = append(db.rows.keys, key)
		}
	}
	return db.rows, nil
}

func TestProjectWirePreservesScopedIDsAndNestedShapes(t *testing.T) {
	policy := schema.RecordIDPolicy{Kind: schema.RecordIDText}
	sourceID, internal := uuid.New(), uuid.New()
	root := schema.Collection{ID: uuid.New(), Name: "articles", RecordID: policy, View: &schema.ViewSpec{SourceCollectionID: sourceID}}
	child := schema.Collection{ID: uuid.New(), Name: "comments", RecordID: policy}
	for _, name := range []string{"latest", "all", "mixed"} {
		root.Fields = append(root.Fields, schema.Field{Name: name, Relation: &schema.RelationSpec{TargetCollectionID: child.ID}})
	}
	child.Fields = []schema.Field{{Name: "article", Relation: &schema.RelationSpec{TargetCollectionID: root.ID}}}
	catalog := schema.Catalog{Collections: map[string]schema.Collection{root.Name: root, child.Name: child}}
	publicChild := strings.ReplaceAll(uuid.NewString(), "-", "")
	db := &projectedIDDB{rows: &projectedIDRows{known: map[identityKey]string{
		{sourceID, internal}: "PublicArticle", {child.ID, internal}: publicChild,
	}}}
	raw := strings.ToUpper(internal.String())
	shared := map[string]any{"id": raw, "article": raw}
	typed := map[string]any{"id": raw}
	reverse := map[string]any{"id": raw, "article": raw}
	unknown := map[string]any{"id": raw}
	input := map[string]any{
		"id": raw, "latest": raw, "all": []string{raw, raw}, "mixed": []any{"literal", raw},
		"expand": map[string]any{
			"latest": shared, "all": []map[string]any{typed, shared},
			"comments_via_article": []any{nil, "ignored", reverse}, "unknown": unknown,
		},
	}
	affected, err := New(nil).ProjectWire(t.Context(), db, catalog, root, input, input)
	if err != nil || !affected || db.rows.queries != 1 || !db.rows.closed || len(db.requested) != 2 {
		t.Fatalf("affected=%t, err=%v, queries=%d, closed=%t, keys=%v", affected, err, db.rows.queries, db.rows.closed, db.requested)
	}
	if input["id"] != "PublicArticle" || input["latest"] != publicChild || shared["id"] != publicChild ||
		shared["article"] != "PublicArticle" || typed["id"] != publicChild || unknown["id"] != raw ||
		reverse["id"] != publicChild || reverse["article"] != "PublicArticle" ||
		!reflect.DeepEqual(input["all"], []string{publicChild, publicChild}) ||
		!reflect.DeepEqual(input["mixed"], []any{"literal", publicChild}) {
		t.Fatalf("projected response = %#v", input)
	}
}

func TestProjectWireLeavesPartialLookupsUnapplied(t *testing.T) {
	collection := schema.Collection{ID: uuid.New(), RecordID: schema.RecordIDPolicy{Kind: schema.RecordIDText}}
	first, second := uuid.New(), uuid.New()
	for _, streamErr := range []error{nil, context.Canceled} {
		db := &projectedIDDB{rows: &projectedIDRows{known: map[identityKey]string{{collection.ID, first}: "public"}, err: streamErr}}
		a, b := map[string]any{"id": first.String()}, map[string]any{"id": second.String()}
		affected, err := New(nil).ProjectWire(t.Context(), db, schema.Catalog{}, collection, a, b)
		want := streamErr
		if want == nil {
			want = ErrNotFound
		}
		if !errors.Is(err, want) || affected || !db.rows.closed || a["id"] != first.String() || b["id"] != second.String() {
			t.Fatalf("affected=%t, error=%v, closed=%t, records=%#v/%#v", affected, err, db.rows.closed, a, b)
		}
	}
}

func TestProjectWireUUIDOnlyPreservesRelationRepresentations(t *testing.T) {
	collection := schema.Collection{ID: uuid.New(), Name: "nodes"}
	collection.Fields = []schema.Field{{Name: "links", Relation: &schema.RelationSpec{TargetCollectionID: collection.ID}}}
	catalog := schema.Catalog{Collections: map[string]schema.Collection{collection.Name: collection}}
	internal := uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000001")
	upper := strings.ToUpper(internal.String())
	for _, test := range []struct {
		value, want any
		invalid     bool
	}{
		{[]string(nil), []string{}, false},
		{[]any(nil), []any{}, false},
		{[]string{upper}, []string{internal.String()}, false},
		{[]any{upper, "literal"}, []any{internal.String(), "literal"}, false},
		{[]string{"literal"}, nil, true},
		{[]any{42}, nil, true},
	} {
		record := map[string]any{"id": upper, "links": test.value}
		affected, err := New(nil).ProjectWire(t.Context(), nil, catalog, collection, record)
		if test.invalid {
			if !errors.Is(err, ErrInvalid) || affected || record["id"] != upper || !reflect.DeepEqual(record["links"], test.value) {
				t.Fatalf("failed projection changed %v to %#v, err=%v", test.value, record, err)
			}
		} else if affected || err != nil || record["id"] != internal.String() || !reflect.DeepEqual(record["links"], test.want) {
			t.Fatalf("UUID projection %v = %#v, error=%v, affected=%t", test.value, record, err, affected)
		}
	}
}

func TestProjectWireDistinguishesForwardFieldContainingReverseSeparator(t *testing.T) {
	root := schema.Collection{ID: uuid.New(), Name: "posts"}
	target := schema.Collection{ID: uuid.New(), Name: "accounts", RecordID: schema.RecordIDPolicy{Kind: schema.RecordIDText}}
	root.Fields = []schema.Field{{Name: "owner_via_import", Relation: &schema.RelationSpec{TargetCollectionID: target.ID}}}
	catalog := schema.Catalog{Collections: map[string]schema.Collection{root.Name: root, target.Name: target}}
	internal := uuid.New()
	expanded := map[string]any{"id": internal.String()}
	record := map[string]any{"expand": map[string]any{"owner_via_import": expanded}}
	db := &projectedIDDB{rows: &projectedIDRows{known: map[identityKey]string{{target.ID, internal}: "person"}}}
	affected, err := New(nil).ProjectWire(t.Context(), db, catalog, root, record)
	if err != nil || !affected || expanded["id"] != "person" {
		t.Fatalf("forward expansion = %#v, affected=%t, err=%v", expanded, affected, err)
	}
}
