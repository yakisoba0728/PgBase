package query

import (
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/cursor"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func compileRelationFilterSQL(t *testing.T, catalog schema.Catalog, root schema.Collection, filter string, compat bool) string {
	t.Helper()
	node := mustParseFilter(t, filter)
	if compat {
		node = usePercentWildcards(node)
	}
	plan, err := compileRelationListPlan(catalog, root, node, nil)
	if err != nil {
		t.Fatalf("compile %q: %v", filter, err)
	}
	renderer := &relationSQLRenderer{builder: &statementBuilder{}, root: root, catalog: catalog}
	sql, err := compilePlannedRelationFilter(plan.filter, renderer, relationRootAlias)
	if err != nil {
		t.Fatalf("render %q: %v", filter, err)
	}
	return sql
}

// compat=pocketbase follows PocketBase (and the access-rule compiler): a
// non-? operator on a multi-valued path is all-match, ?op is any-match.
// Native filters keep any-match on every relation path.
func TestPocketBaseCompatMultiValuedRelationPathsUseAllMatch(t *testing.T) {
	t.Parallel()
	catalog, posts := relationFilterSortCatalog()
	people := catalog.Collections["relation_people"]
	const reviewer = "22222222-2222-4222-8222-222222222222"
	for _, test := range []struct {
		name     string
		root     schema.Collection
		filter   string
		compat   bool
		allMatch bool
		match    string
	}{
		{name: "compat_eq", root: posts, filter: `reviewers.name = 'Ada'`, compat: true, allMatch: true, match: `."name" = $1), false)`},
		{name: "compat_ne", root: posts, filter: `reviewers.name != 'Ada'`, compat: true, allMatch: true, match: `."name" != $1), false)`},
		{name: "compat_contains", root: posts, filter: `reviewers.name ~ 'Ad'`, compat: true, allMatch: true, match: `."name" LIKE $1 ESCAPE '\'), false)`},
		{name: "compat_null", root: posts, filter: `reviewers.name = null`, compat: true, allMatch: true, match: `."name" IS NULL), false)`},
		{name: "compat_direct_terminal", root: posts, filter: `reviewers = '` + reviewer + `'`, compat: true, allMatch: true, match: `."id" = $1), false)`},
		{name: "compat_back_relation", root: people, filter: `relation_posts_via_owner.owner = '` + reviewer + `'`, compat: true, allMatch: true, match: `."id" = $1), false)`},
		{name: "compat_any_eq", root: posts, filter: `reviewers.name ?= 'Ada'`, compat: true, match: `."name" = $1)`},
		{name: "compat_any_ne", root: posts, filter: `reviewers.name ?!= 'Ada'`, compat: true, match: `."name" != $1)`},
		{name: "compat_single_relation", root: posts, filter: `owner.name = 'Ada'`, compat: true, match: `."name" = $1)`},
		{name: "compat_each", root: posts, filter: `reviewers.name:each = 'Ada'`, compat: true, match: `."name" != $1)`},
		{name: "native_eq", root: posts, filter: `reviewers.name = 'Ada'`, match: `."name" = $1)`},
		{name: "native_ne", root: posts, filter: `reviewers.name != 'Ada'`, match: `."name" != $1)`},
		{name: "native_any_eq", root: posts, filter: `reviewers.name ?= 'Ada'`, match: `."name" = $1)`},
		{name: "native_direct_terminal", root: posts, filter: `reviewers = '` + reviewer + `'`, match: `."id" = $1)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			sql := compileRelationFilterSQL(t, catalog, test.root, test.filter, test.compat)
			if !strings.Contains(sql, test.match) {
				t.Fatalf("SQL = %q, want match %q", sql, test.match)
			}
			if test.allMatch {
				if !strings.HasPrefix(sql, "NOT (EXISTS (SELECT 1 FROM ") || !strings.Contains(sql, " AND NOT COALESCE((") {
					t.Fatalf("SQL = %q, want NOT EXISTS ... WHERE NOT COALESCE(match, false)", sql)
				}
				return
			}
			if strings.Contains(sql, "COALESCE") {
				t.Fatalf("SQL = %q, want any-match EXISTS", sql)
			}
			if test.name == "compat_each" {
				if !strings.HasPrefix(sql, "NOT (EXISTS (SELECT 1 FROM ") {
					t.Fatalf("SQL = %q, want :each mismatch form", sql)
				}
				return
			}
			if !strings.HasPrefix(sql, "EXISTS (SELECT 1 FROM ") {
				t.Fatalf("SQL = %q, want any-match EXISTS", sql)
			}
		})
	}
	// Native = and ?= stay the same any-match predicate.
	if native, any := compileRelationFilterSQL(t, catalog, posts, `reviewers.name = 'Ada'`, false), compileRelationFilterSQL(t, catalog, posts, `reviewers.name ?= 'Ada'`, false); native != any {
		t.Fatalf("native = %q, native ?= %q, want identical any-match SQL", native, any)
	}
}

// A compat cursor for an all-match comparison must never resume the native
// (any-match) query or the compat ?op query with the same text.
func TestPocketBaseCompatAllMatchCursorFingerprintIsDistinct(t *testing.T) {
	t.Parallel()
	catalog, posts := relationFilterSortCatalog()
	codec := cursor.NewCodec([]byte("0123456789abcdef0123456789abcdef"))
	fingerprint := func(filter string, compat bool) string {
		node := mustParseFilter(t, filter)
		if compat {
			node = usePercentWildcards(node)
		}
		plan, err := compileRelationListPlan(catalog, posts, node, nil)
		if err != nil {
			t.Fatalf("compile %q: %v", filter, err)
		}
		digest, err := cursorV5QueryFingerprint(codec, plan.filter)
		if err != nil {
			t.Fatalf("fingerprint %q: %v", filter, err)
		}
		return string(digest)
	}
	compatAll := fingerprint(`reviewers.name = 'Ada'`, true)
	compatAny := fingerprint(`reviewers.name ?= 'Ada'`, true)
	native := fingerprint(`reviewers.name = 'Ada'`, false)
	if compatAll == compatAny || compatAll == native {
		t.Fatal("compat all-match cursor fingerprint collides with an any-match query")
	}
	// Scalar and single-relation comparisons render the same SQL in both
	// modes, so their fingerprints stay unchanged.
	if fingerprint(`owner.name = 'Ada'`, true) != fingerprint(`owner.name = 'Ada'`, false) {
		t.Fatal("single-relation fingerprint changed between native and compat")
	}
}
