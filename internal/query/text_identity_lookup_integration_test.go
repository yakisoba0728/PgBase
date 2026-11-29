//go:build integration

package query

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	textIdentityExplainPeople = 1_000
	textIdentityExplainPosts  = 100_000
	// An index-served equality reads the matching rows; the per-row identity
	// probe it replaced read every root row.
	textIdentityExplainMaximumRootRows = 200
)

// Equality on a text identity resolves the literal once and compares internal
// ids; every other shape keeps comparing each row's external id. Both must
// select the same records.
func TestTextIdentityEqualityLookupMatchesExternalIDComparison(t *testing.T) {
	pool, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	policy := &schema.RecordIDPolicy{Kind: schema.RecordIDText, MinLength: 1, MaxLength: 32, Pattern: `^[A-Za-z0-9]+$`}
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "lookup_people", RecordID: policy})
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{
		Name: "lookup_posts", RecordID: policy,
		Fields: []schema.FieldInput{{Name: "owner", Type: schema.TypeRelation, Indexed: true, Relation: &schema.RelationInput{TargetCollection: "lookup_people", Cardinality: schema.RelationSingle}}},
	})
	alias := func(collection string, internal uuid.UUID, external string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into pgbase_meta.record_identities(collection_id,collection_kind,scope_id,internal_id,external_id) select id,'base',id,$2,$3 from pgbase_meta.collections where name=$1`, collection, internal, external); err != nil {
			t.Fatal(err)
		}
	}
	people := map[string]uuid.UUID{}
	for _, name := range []string{"Alpha", "Zulu"} {
		record, err := records.Create(ctx, "lookup_people", nil)
		if err != nil {
			t.Fatal(err)
		}
		people[name] = uuid.MustParse(record["id"].(string))
		alias("lookup_people", people[name], name)
	}
	posts := map[string]string{}
	for name, owner := range map[string]string{"PostAlpha": "Alpha", "PostZulu": "Zulu", "PostNone": ""} {
		input := map[string]json.RawMessage{}
		if owner != "" {
			input["owner"] = json.RawMessage(`"` + people[owner].String() + `"`)
		}
		record, err := records.Create(ctx, "lookup_posts", input)
		if err != nil {
			t.Fatal(err)
		}
		posts[name] = record["id"].(string)
		alias("lookup_posts", uuid.MustParse(posts[name]), name)
	}
	// "Alpha" is also an external id in the posts scope: identities are
	// scoped per collection, so it must not match a post filter.
	principal := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	for _, test := range []struct {
		filter string
		want   []string
	}{
		{`id = "PostAlpha"`, []string{"PostAlpha"}},
		{`id ?= "PostAlpha"`, []string{"PostAlpha"}},
		{`"PostAlpha" = id`, []string{"PostAlpha"}},
		{`id = "Missing"`, nil},
		{`id = "Alpha"`, nil},
		{`id = "PostAlpha" || id = "PostZulu"`, []string{"PostAlpha", "PostZulu"}},
		{`id != "PostAlpha"`, []string{"PostNone", "PostZulu"}},
		{`id != "Missing"`, []string{"PostAlpha", "PostNone", "PostZulu"}},
		{`owner = "Alpha"`, []string{"PostAlpha"}},
		{`owner ?= "Zulu"`, []string{"PostZulu"}},
		{`owner.id = "Zulu"`, []string{"PostZulu"}},
		{`owner = "Missing"`, nil},
		{`owner = "PostAlpha"`, nil},
		{`owner = "Alpha" || id = "PostNone"`, []string{"PostAlpha", "PostNone"}},
	} {
		page, err := ListPocketBase(ctx, records, PocketBaseListRequest{ListRequest: ListRequest{
			Principal: principal, Collection: "lookup_posts", Filter: test.filter,
		}, Page: 1, PerPage: 10})
		if err != nil {
			t.Fatalf("filter %s: %v", test.filter, err)
		}
		want := make([]string, 0, len(test.want))
		for _, name := range test.want {
			want = append(want, posts[name])
		}
		got := recordIDs(page.Items)
		sort.Strings(got)
		sort.Strings(want)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("filter %s = %v, want %v (%v)", test.filter, got, want, test.want)
		}
	}
}

// A text-identity id equality must be served by the root primary key and a
// relation equality by the relation column's index, not by probing the
// identity table once per root row.
func TestTextIdentityEqualityUsesIndexes(t *testing.T) {
	_, pool, schemas, _ := newR0QueryServiceTest(t)
	ctx := context.Background()
	policy := &schema.RecordIDPolicy{Kind: schema.RecordIDText, MinLength: 1, MaxLength: 32, Pattern: `^[A-Za-z0-9]+$`}
	people := applyR0QueryCollection(t, schemas, schema.CreateCollectionInput{Name: "lookup_explain_people", RecordID: policy})
	posts := applyR0QueryCollection(t, schemas, schema.CreateCollectionInput{
		Name: "lookup_explain_posts", RecordID: policy,
		Fields: []schema.FieldInput{{Name: "owner", Type: schema.TypeRelation, Indexed: true, Relation: &schema.RelationInput{TargetCollection: people.Name, Cardinality: schema.RelationSingle}}},
	})
	// The fixture is bulk-loaded on one connection without the service's
	// statement timeout, which a shared, busy test server can exceed.
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Exec(ctx, "SET max_parallel_workers_per_gather = 0"); err != nil {
		t.Fatal(err)
	}
	peopleTable := pgx.Identifier{"app", people.TableName}.Sanitize()
	postsTable := pgx.Identifier{"app", posts.TableName}.Sanitize()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO ` + peopleTable + ` (id, created_at, updated_at)
			SELECT md5('lookup-person-' || value::text)::uuid, now(), now() FROM generate_series(1, $1::integer) AS generated(value)`,
			[]any{textIdentityExplainPeople}},
		{`INSERT INTO pgbase_meta.record_identities(collection_id,collection_kind,scope_id,internal_id,external_id)
			SELECT $1, 'base', $1, md5('lookup-person-' || value::text)::uuid, 'u' || value::text FROM generate_series(1, $2::integer) AS generated(value)`,
			[]any{people.ID, textIdentityExplainPeople}},
		{`INSERT INTO ` + postsTable + ` (id, created_at, updated_at, owner)
			SELECT md5('lookup-post-' || value::text)::uuid,
				'2020-01-01 00:00:00+00'::timestamptz + value * interval '1 millisecond', now(),
				md5('lookup-person-' || (value % $2::integer + 1)::text)::uuid
			FROM generate_series(1, $1::integer) AS generated(value)`,
			[]any{textIdentityExplainPosts, textIdentityExplainPeople}},
		{`INSERT INTO pgbase_meta.record_identities(collection_id,collection_kind,scope_id,internal_id,external_id)
			SELECT $1, 'base', $1, md5('lookup-post-' || value::text)::uuid, 'p' || value::text FROM generate_series(1, $2::integer) AS generated(value)`,
			[]any{posts.ID, textIdentityExplainPosts}},
		{"ANALYZE " + peopleTable, nil},
		{"ANALYZE " + postsTable, nil},
		{"ANALYZE pgbase_meta.record_identities", nil},
	} {
		if _, err := connection.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := schemas.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	postIndexes := map[string]bool{}
	indexRows, err := connection.Query(ctx, `SELECT indexname FROM pg_indexes WHERE schemaname = 'app' AND tablename = $1`, posts.TableName)
	if err != nil {
		t.Fatal(err)
	}
	for indexRows.Next() {
		var name string
		if err := indexRows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		postIndexes[name] = true
	}
	indexRows.Close()
	for _, test := range []struct {
		filter, column string
		rows           int
	}{
		{filter: `id = "p50000"`, column: "id", rows: 1},
		{filter: `id = "p50000" || id = "p70000"`, column: "id", rows: 2},
		{filter: `owner = "u500"`, column: "owner", rows: textIdentityExplainPosts / textIdentityExplainPeople},
		{filter: `owner.id = "u500"`, column: "owner", rows: textIdentityExplainPosts / textIdentityExplainPeople},
	} {
		t.Run(test.filter, func(t *testing.T) {
			filter := mustParseFilter(t, test.filter)
			relation, err := compileRelationListPlan(catalog, catalog.Collections[posts.Name], filter, effectiveSortKeys(nil))
			if err != nil {
				t.Fatal(err)
			}
			statement, err := plannedRootPlan(filter, relation).pageStatement(nil, 201)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := connection.QueryRow(ctx,
				"EXPLAIN (ANALYZE, FORMAT JSON, COSTS OFF, TIMING OFF, SUMMARY OFF) "+statement.SQL,
				statement.Args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var explained []keysetExplainEnvelope
			if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
				t.Fatalf("decode EXPLAIN = %v envelopes=%d raw=%s", err, len(explained), raw)
			}
			top := explained[0].Plan
			if top.ActualRows != float64(test.rows) {
				t.Fatalf("page rows = %v, want %d; plan=%s", top.ActualRows, test.rows, raw)
			}
			if seq := keysetFindExplainNode(top, func(node keysetExplainNode) bool {
				return node.NodeType == "Seq Scan" && node.RelationName == posts.TableName
			}); seq != nil {
				t.Fatalf("plan scans every post: %s", raw)
			}
			seek := keysetFindExplainNode(top, func(node keysetExplainNode) bool {
				return strings.Contains(node.IndexCond, "("+test.column+" = ") && postIndexes[node.IndexName]
			})
			if seek == nil {
				t.Fatalf("no index condition on posts.%s; plan=%s", test.column, raw)
			}
			if seek.ActualRows > textIdentityExplainMaximumRootRows {
				t.Fatalf("index scan read %v rows, want at most %d; plan=%s", seek.ActualRows, textIdentityExplainMaximumRootRows, raw)
			}
		})
	}
}
