package query

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCompileScalarPredicateUsesSharedBoundedGrammar(t *testing.T) {
	fields := map[string]ScalarKind{"name": ScalarString, "system": ScalarBool, "created": ScalarTime, "fieldCount": ScalarNumber}
	predicate, err := CompileScalarPredicate(`(name:lower ~ 'alpha%' && system = true) || fieldCount >= 3`, fields)
	if err != nil {
		t.Fatal(err)
	}
	if !predicate.Evaluate(map[string]ScalarValue{"name": {String: "Alpha records"}, "system": {Bool: true}, "fieldCount": {Number: 1}}) {
		t.Fatal("expected lower/percent predicate to match")
	}
	if !predicate.Evaluate(map[string]ScalarValue{"name": {String: "other"}, "system": {Bool: false}, "fieldCount": {Number: 3}}) {
		t.Fatal("expected numeric predicate to match")
	}
	if predicate.Evaluate(map[string]ScalarValue{"name": {String: "other"}, "system": {Bool: true}, "fieldCount": {Number: 1}}) {
		t.Fatal("unexpected predicate match")
	}
	if _, err = CompileScalarPredicate(`created >= '2026-01-01T00:00:00Z'`, fields); err != nil {
		t.Fatal(err)
	}
	if _, err = CompileScalarPredicate(`unknown = 'value'`, fields); err == nil {
		t.Fatal("unknown field accepted")
	}
	fieldComparison, err := CompileScalarPredicate(`fieldCount > indexCount`, map[string]ScalarKind{"fieldCount": ScalarNumber, "indexCount": ScalarNumber})
	if err != nil || !fieldComparison.Evaluate(map[string]ScalarValue{"fieldCount": {Number: 2}, "indexCount": {Number: 1}}) {
		t.Fatalf("field comparison=%v", err)
	}
	if _, err = CompileScalarPredicate(`name:upper = 'alpha'`, fields); err == nil {
		t.Fatal("unsupported modifier accepted")
	}
	if _, err = CompileScalarPredicate(`system ~ 'true'`, fields); err == nil {
		t.Fatal("contains on boolean accepted")
	}
	if _, err = CompileScalarPredicate(`created = 'not-a-time'`, fields); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
	percent, err := CompileScalarPredicate(`name ~ 'alpha%'`, fields)
	if err != nil || !percent.Evaluate(map[string]ScalarValue{"name": {String: "alphabet"}}) || percent.Evaluate(map[string]ScalarValue{"name": {String: "my alpha"}}) {
		t.Fatalf("percent wildcard err=%v", err)
	}
	star, err := CompileScalarPredicate(`name ~ 'alpha*'`, fields)
	if err != nil || !star.Evaluate(map[string]ScalarValue{"name": {String: "alpha*beta"}}) || star.Evaluate(map[string]ScalarValue{"name": {String: "alphabet"}}) {
		t.Fatalf("star literal err=%v", err)
	}
	escaped, err := CompileScalarPredicate(`name ~ 'a_b'`, fields)
	if err != nil || !escaped.Evaluate(map[string]ScalarValue{"name": {String: "a_b"}}) || escaped.Evaluate(map[string]ScalarValue{"name": {String: "axb"}}) {
		t.Fatalf("underscore escape err=%v", err)
	}
}

func TestScalarTimeComparisonsPreserveNanosecondPrecision(t *testing.T) {
	fields := map[string]ScalarKind{"left": ScalarTime, "right": ScalarTime}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	later := base.Add(time.Nanosecond)
	values := map[string]ScalarValue{"left": {Time: base}, "right": {Time: later}}
	for expression, want := range map[string]bool{
		"left = right":                   false,
		"left != right":                  true,
		"left < right":                   true,
		"left >= right":                  false,
		"right > '2026-01-01T00:00:00Z'": true,
		"right = '2026-01-01T00:00:00Z'": false,
	} {
		predicate, err := CompileScalarPredicate(expression, fields)
		if err != nil {
			t.Fatalf("CompileScalarPredicate(%q): %v", expression, err)
		}
		if got := predicate.Evaluate(values); got != want {
			t.Errorf("Evaluate(%q) = %v, want %v", expression, got, want)
		}
	}
}

func TestScalarAnyMatchOperatorsNormalizeForSingleValueOperands(t *testing.T) {
	fields := map[string]ScalarKind{"count": ScalarNumber, "other": ScalarNumber, "name": ScalarString}
	values := map[string]ScalarValue{"count": {Number: 3}, "other": {Number: 2}, "name": {String: "alphabet"}}
	for _, test := range []struct {
		expression string
		want       bool
	}{
		{`count ?= 3`, true}, {`count ?!= 3`, false},
		{`count ?< 4`, true}, {`count ?<= 3`, true}, {`count ?> 2`, true}, {`count ?>= 3`, true},
		{`count ?> other`, true}, {`count ?<= other`, false},
		{`3 ?= count`, true}, {`3 ?!= count`, false},
		{`2 ?< count`, true}, {`3 ?<= count`, true}, {`4 ?> count`, true}, {`3 ?>= count`, true},
		{`name ?~ 'alpha%'`, true}, {`name ?!~ 'omega'`, true},
		{`'alphabet soup' ?~ name`, true}, {`'omega' ?!~ name`, true},
	} {
		t.Run(test.expression, func(t *testing.T) {
			predicate, err := CompileScalarPredicate(test.expression, fields)
			if err != nil {
				t.Fatalf("CompileScalarPredicate: %v", err)
			}
			if got := predicate.Evaluate(values); got != test.want {
				t.Fatalf("Evaluate() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestMatchLikeWildcardBacktracking(t *testing.T) {
	for _, test := range []struct {
		value, pattern string
		want           bool
	}{
		{"", "", true}, {"", "%", true}, {"", "_", false},
		{"a", "", false}, {"abc", "a%c", true}, {"abc", "a%d", false},
		{"한글", "_글", true}, {"한글", "한_", true}, {"한글", "___", false},
		{"abc", "%_%", true}, {"abc", "a__", true}, {"ab", "a__", false},
		{"a%c", `a\%c`, true}, {"abc", `a\%c`, false}, {"a_c", `a\_c`, true},
		{`a\c`, `a\\c`, true}, {`a\`, `a\`, true}, {"ab_", `%b\_`, true},
		{strings.Repeat("a", 24), strings.Repeat("%a", 12) + "%b", false},
		{strings.Repeat("a", 128), strings.Repeat("%a", 64) + "%b", false},
	} {
		if got := matchLike([]rune(test.value), []rune(test.pattern)); got != test.want {
			t.Errorf("matchLike(%q, %q) = %v, want %v", test.value, test.pattern, got, test.want)
		}
	}
}

func TestScalarPredicateBindsSchemaAndKeepsDynamicOperands(t *testing.T) {
	fields := map[string]ScalarKind{
		"name": ScalarString, "pattern": ScalarString, "name:isset": ScalarBool,
		"status:changed": ScalarBool, "records": ScalarNumber, "created": ScalarTime,
	}
	predicate, err := CompileScalarPredicate(
		`name:isset = status:changed && name:lower ~ pattern:lower && records >= 1.5 && created >= '2026-01-01T01:00:00+01:00'`, fields)
	if err != nil {
		t.Fatal(err)
	}
	clear(fields)
	row := map[string]ScalarValue{
		"name": {String: "Alpha"}, "pattern": {String: "AL%"},
		"name:isset": {Bool: true}, "status:changed": {Bool: true},
		"records": {Number: 1.5}, "created": {Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	if !predicate.Evaluate(row) {
		t.Fatal("compiled bindings changed with the input schema")
	}
	row["pattern"] = ScalarValue{String: "Beta"}
	if predicate.Evaluate(row) {
		t.Fatal("comparison retained a previous row's pattern")
	}
	row["pattern"] = ScalarValue{String: "PH"}
	row["status:changed"] = ScalarValue{Bool: false}
	if predicate.Evaluate(row) {
		t.Fatal("predicate ignored a changed flag")
	}
	if (ScalarPredicate{}).Evaluate(row) {
		t.Fatal("empty predicate matched a row")
	}
}

func TestParseScalarSortUsesMetadataColumns(t *testing.T) {
	fields := map[string]ScalarKind{"fieldCount": ScalarNumber, "tableName": ScalarString}
	keys, err := ParseScalarSort("-fieldCount,+tableName", fields)
	if err != nil || !slices.Equal(keys, []SortKey{{Field: "fieldCount", Desc: true}, {Field: "tableName"}}) {
		t.Fatalf("keys=%v error=%v", keys, err)
	}
	for _, input := range []string{"fieldCount,-fieldCount", "fieldcount", "other", "tableName.id", "@rowid", "@random", "-+fieldCount", "tableName,"} {
		if _, err := ParseScalarSort(input, fields); err == nil {
			t.Errorf("accepted invalid sort %q", input)
		}
	}
	if _, err := parseSort("fieldCount"); err == nil {
		t.Error("record sort accepted a mixed case metadata column")
	}
}
