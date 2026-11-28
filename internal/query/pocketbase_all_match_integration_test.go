//go:build integration

package query

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Posts tagged [spam,news], [news] and []. compat=pocketbase filters follow
// PocketBase on the multiple relation (non-? operators are all-match, so an
// untagged post passes; ?op is any-match) and agree with a listRule of the
// same text. Native filters stay any-match.
func TestPocketBaseCompatMultiRelationFilterAllMatchAgreesWithListRule(t *testing.T) {
	pool, schemas, records := newRecordServiceTest(t)
	ctx := context.Background()
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "all_match_tags", Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText, Required: true},
	}})
	applyRecordCollection(t, schemas, schema.CreateCollectionInput{Name: "all_match_posts", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText, Required: true},
		{Name: "tags", Type: schema.TypeRelation, Relation: &schema.RelationInput{
			TargetCollection: "all_match_tags", Cardinality: schema.RelationMultiple,
			MinSelect: relationFilterInt(0), MaxSelect: relationFilterInt(4), OnDelete: schema.RelationRestrict,
		}},
	}})
	create := func(collection string, values map[string]json.RawMessage) string {
		t.Helper()
		record, err := records.Create(ctx, collection, values)
		if err != nil {
			t.Fatal(err)
		}
		return record["id"].(string)
	}
	spam := create("all_match_tags", map[string]json.RawMessage{"name": json.RawMessage(`"spam"`)})
	news := create("all_match_tags", map[string]json.RawMessage{"name": json.RawMessage(`"news"`)})
	both := create("all_match_posts", map[string]json.RawMessage{"title": json.RawMessage(`"both"`)})
	onlyNews := create("all_match_posts", map[string]json.RawMessage{"title": json.RawMessage(`"news"`)})
	untagged := create("all_match_posts", map[string]json.RawMessage{"title": json.RawMessage(`"untagged"`)})
	edge := pgx.Identifier{"pgbase_relation", schema.NewRelationPhysicalNames("all_match_posts", "tags").MultiTable}.Sanitize()
	if _, err := pool.Exec(ctx, `insert into `+edge+` (source_id, target_id, position) values ($1,$2,0), ($1,$3,1), ($4,$3,0)`,
		uuid.MustParse(both), uuid.MustParse(spam), uuid.MustParse(news), uuid.MustParse(onlyNews)); err != nil {
		t.Fatal(err)
	}

	set := func(ids ...string) []string {
		out := append([]string{}, ids...)
		sort.Strings(out)
		return out
	}
	listed := func(t *testing.T, request ListRequest) []string {
		t.Helper()
		request.Collection, request.Limit = "all_match_posts", 20
		page, err := records.List(ctx, request)
		if err != nil {
			t.Fatalf("list filter=%q compat=%t: %v", request.Filter, request.PocketBaseCompatibility, err)
		}
		return set(recordIDs(page.Items)...)
	}
	admin := Principal{Kind: PrincipalAdministrator, ID: uuid.New()}
	cases := []struct {
		filter         string
		compat, native []string
	}{
		{`tags.name = 'news'`, set(onlyNews, untagged), set(both, onlyNews)},
		{`tags.name != 'spam'`, set(onlyNews, untagged), set(both, onlyNews)},
		{`tags.name ?= 'spam'`, set(both), set(both)},
		{`tags.name ?= 'news'`, set(both, onlyNews), set(both, onlyNews)},
		{`tags.name ?!= 'spam'`, set(both, onlyNews), set(both, onlyNews)},
		{`tags = '` + news + `'`, set(onlyNews, untagged), set(both, onlyNews)},
		{`tags ?= '` + spam + `'`, set(both), set(both)},
	}
	for _, test := range cases {
		t.Run("filter "+test.filter, func(t *testing.T) {
			if got := listed(t, ListRequest{Principal: admin, Filter: test.filter, PocketBaseCompatibility: true}); !reflect.DeepEqual(got, test.compat) {
				t.Fatalf("compat = %v, want %v", got, test.compat)
			}
			page, err := ListPocketBase(ctx, records, PocketBaseListRequest{ListRequest: ListRequest{Principal: admin, Collection: "all_match_posts", Filter: test.filter}, Page: 1, PerPage: 20})
			if err != nil || !reflect.DeepEqual(set(recordIDs(page.Items)...), test.compat) || page.TotalItems != int64(len(test.compat)) {
				t.Fatalf("compat page = %v total %d err %v, want %v", recordIDs(page.Items), page.TotalItems, err, test.compat)
			}
			if got := listed(t, ListRequest{Principal: admin, Filter: test.filter}); !reflect.DeepEqual(got, test.native) {
				t.Fatalf("native = %v, want %v", got, test.native)
			}
		})
	}
	// Native :each is the all-match form.
	if got := listed(t, ListRequest{Principal: admin, Filter: `tags.name:each = 'news'`}); !reflect.DeepEqual(got, set(onlyNews, untagged)) {
		t.Fatalf("native :each = %v", got)
	}

	// The same text as a stored listRule selects the same rows as the compat filter.
	user := Principal{Kind: identity.User, ID: uuid.New()}
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.users(id,email,password_hash,active,created_at,updated_at)
		values($1,'all-match@example.test','test',true,transaction_timestamp(),transaction_timestamp())`, user.ID); err != nil {
		t.Fatal(err)
	}
	catalog, err := schemas.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	allow := accessrule.Rule{Op: "allow"}
	storeRules := func(collection string, list accessrule.Rule) {
		t.Helper()
		raw, err := json.Marshal(accessrule.Rules{List: list, View: allow, Create: allow, Update: allow, Delete: allow})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pgbase_meta.collection_rules(collection_id,rules) values($1,$2::jsonb)
			on conflict(collection_id) do update set rules=excluded.rules,revision=pgbase_meta.collection_rules.revision+1`,
			catalog.Collections[collection].ID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"all_match_tags", "all_match_posts"} {
		if _, err := recordaccess.NewService(pool).Set(ctx, name, true); err != nil {
			t.Fatal(err)
		}
		storeRules(name, allow)
	}
	for _, test := range cases {
		t.Run("rule "+test.filter, func(t *testing.T) {
			rule, err := ParseAccessRule(test.filter)
			if err != nil {
				t.Fatal(err)
			}
			storeRules("all_match_posts", rule)
			byRule := listed(t, ListRequest{Principal: user})
			storeRules("all_match_posts", allow)
			byFilter := listed(t, ListRequest{Principal: user, Filter: test.filter, PocketBaseCompatibility: true})
			if !reflect.DeepEqual(byRule, byFilter) || !reflect.DeepEqual(byRule, test.compat) {
				t.Fatalf("listRule = %v, compat filter = %v, want %v", byRule, byFilter, test.compat)
			}
		})
	}
}
