package query

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/cursor"
)

// A cursor traversal must apply the same time-macro bound on every page and
// recompute the query fingerprint its first page signed, however far the
// clock has moved between the requests.
func TestRootPlanAtMacroTimeBindsEveryPageToOneReferenceTime(t *testing.T) {
	t.Parallel()

	catalog, posts := relationFilterSortCatalog()
	codec := cursor.NewCodec([]byte("0123456789abcdef0123456789abcdef"))
	plan := func(expression string) rootPlan {
		t.Helper()
		filter := mustParseFilter(t, expression)
		relation, err := compileRelationListPlan(catalog, posts, filter, effectiveSortKeys(nil))
		if err != nil {
			t.Fatalf("compile %q: %v", expression, err)
		}
		return plannedRootPlan(filter, relation)
	}
	fingerprint := func(p rootPlan) []byte {
		t.Helper()
		value, err := cursorV5QueryFingerprint(codec, p.relation.filter)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	reference := time.Date(2026, 11, 29, 23, 59, 59, 123456789, time.UTC)

	for _, expression := range []string{
		"created_at <= @now",
		"created_at >= @todayStart && created_at <= @todayEnd",
		"(created_at > @yesterday || created_at < @monthStart) && created_at != @yearEnd",
	} {
		// Two parses at different wall-clock instants, both bound to the
		// traversal's reference time, are one query.
		first := plan(expression)
		time.Sleep(time.Millisecond)
		second := plan(expression)
		original := fingerprint(first)
		if !bytes.Equal(fingerprint(first.atMacroTime(reference)), fingerprint(second.atMacroTime(reference))) {
			t.Fatalf("%q: fingerprints differ for one reference time", expression)
		}
		// One second later (the next day) the bound differs; binding never
		// mutates the plan it was given.
		if bytes.Equal(fingerprint(first.atMacroTime(reference)), fingerprint(first.atMacroTime(reference.Add(time.Second)))) {
			t.Fatalf("%q: fingerprint ignored the reference time", expression)
		}
		if !bytes.Equal(fingerprint(first), original) {
			t.Fatalf("%q: atMacroTime mutated the source plan", expression)
		}
		bound := first.atMacroTime(reference)
		statement, err := bound.pageStatement(nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, arg := range statement.Args {
			if value, ok := arg.(time.Time); ok && value.Year() != 2026 {
				t.Fatalf("%q: bound argument %v not resolved at the reference time", expression, value)
			}
		}
	}

	numeric := plan("created_at <= @now")
	if again := numeric.atMacroTime(reference); !reflect.DeepEqual(again, numeric.atMacroTime(reference)) {
		t.Fatal("binding one plan twice at one time is not deterministic")
	}
	if plain := plan("created_at <= '2026-01-01T00:00:00Z'"); !reflect.DeepEqual(plain.atMacroTime(reference), plain) {
		t.Fatal("a macro-free plan changed under atMacroTime")
	}
}
