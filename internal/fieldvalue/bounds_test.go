package fieldvalue

import (
	"bytes"
	"strings"
	"testing"
)

func TestDecimalBoundsPreserveAdjacentValuesAndScale(t *testing.T) {
	low := "9007199254740993.00000000000000000001"
	high := "9007199254740993.00000000000000000002"
	opts := Options{Min: &low, Max: &high}
	if err := ValidateDefinition("numeric", opts); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ value, want string }{
		{"9007199254740993", "min"},
		{low, ""},
		{low + "5", ""},
		{high + "0", ""},
		{high + "1", "max"},
		{"9007199254740993e0", "invalid"},
	} {
		if got := ValidateNumeric(tc.value, opts); got != tc.want {
			t.Errorf("ValidateNumeric(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}
	opts.Min, opts.Max = &high, &low
	if err := ValidateDefinition("numeric", opts); err == nil || err.Error() != "invalid numeric bounds" {
		t.Fatalf("reversed exact bounds error = %v", err)
	}
}

func TestDecimalGrammarAndBoundaryMatchWithAndWithoutBounds(t *testing.T) {
	zero, negativeZero := "0", "-0.000"
	exact := strings.Repeat("9", 1000)
	for _, value := range []string{"", ".5", "5.", "+1", "01", "-01", "1e0", exact + "0"} {
		if err := ValidateDefinition("numeric", Options{Max: &value}); err == nil || err.Error() != "invalid numeric bound" {
			t.Errorf("invalid definition length %d error = %v", len(value), err)
		}
		for _, opts := range []Options{{}, {Min: &zero}} {
			if code := ValidateNumeric(value, opts); code != "invalid" {
				t.Errorf("invalid value length %d code = %q", len(value), code)
			}
		}
	}
	if err := ValidateDefinition("numeric", Options{Min: &exact, Max: &exact}); err != nil {
		t.Fatal(err)
	}
	if ValidateNumeric(exact, Options{}) != "" || ValidateNumeric(exact, Options{Max: &exact}) != "" ||
		ValidateNumeric(negativeZero, Options{Min: &zero, Max: &zero}) != "" {
		t.Fatal("rejected an inclusive decimal endpoint")
	}
	invalid := "NaN"
	if code := ValidateNumeric("-1", Options{Min: &zero, Max: &invalid}); code != "min" {
		t.Fatalf("later malformed maximum masked minimum violation: %q", code)
	}
}

func TestSizeBoundsAndSelectionErrorOrder(t *testing.T) {
	negative, zero, one, two := -1, 0, 1, 2
	for _, bounds := range []struct{ low, high *int }{{&negative, nil}, {nil, &negative}, {&two, &one}} {
		if err := ValidateDefinition("text", Options{MinLength: bounds.low, MaxLength: bounds.high}); err == nil || err.Error() != "invalid length bounds" {
			t.Errorf("length bounds error = %v", err)
		}
		opts := Options{MinSelect: bounds.low, MaxSelect: bounds.high, AllowedValues: []string{"a"}}
		if err := ValidateDefinition("jsonb", opts); err == nil || err.Error() != "invalid selection bounds" {
			t.Errorf("selection bounds error = %v", err)
		}
	}
	opts := Options{MinLength: &two, MaxLength: &two}
	for value, want := range map[string]string{"한": "min_length", "한😀": "", "e\u0301": "", "한😀a": "max_length"} {
		if got := ValidateText(value, opts); got != want {
			t.Errorf("ValidateText(%q) = %q, want %q", value, got, want)
		}
	}
	opts = Options{AllowedValues: []string{"red", "blue"}, MinSelect: &zero}
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{nil, ""}, {[]string{"red"}, ""}, {[]string{"unknown"}, "allowed_value"},
		{[]string{"red", "red", "unknown"}, "duplicate_value"},
		{[]string{"red", "unknown", "red"}, "allowed_value"},
		{[]string{"blue", "red"}, ""},
	} {
		if got := ValidateSelection(tc.values, opts); got != tc.want {
			t.Errorf("ValidateSelection(%v) = %q, want %q", tc.values, got, tc.want)
		}
	}
	opts.MaxSelect = &one
	if got := ValidateSelection([]string{"red", "red"}, opts); got != "max_select" {
		t.Fatalf("duplicate masked size violation: %q", got)
	}
}

func TestRandomPatternValidatesAllBranchesBeforeDrawing(t *testing.T) {
	for _, pattern := range []string{"ok|x+", "ok|^invalid", "a{0}", strings.Repeat("x", 1025)} {
		reader := bytes.NewReader(make([]byte, 32))
		expected := ValidateRandomPattern(pattern, 2048)
		_, err := RandomStringByPattern(reader, pattern)
		if expected == nil || err == nil || expected.Error() != err.Error() || reader.Len() != 32 {
			t.Fatalf("validation=%v generation=%v unread=%d", expected, err, reader.Len())
		}
	}
	const pattern = "한{2}x?"
	if ValidateRandomPattern(pattern, 6) == nil || ValidateRandomPattern(pattern, 7) != nil {
		t.Fatal("pattern budget must cover the longest UTF-8 alternative")
	}
}

func TestFilterModifierRejectsRepeatedSuffixes(t *testing.T) {
	for _, value := range []string{"title:lower:each", "title::length", "title:", ":each", "title:other"} {
		if _, _, ok := SplitFilterModifier(value); ok {
			t.Errorf("accepted modifier %q", value)
		}
	}
	if path, modifier, ok := SplitFilterModifier("author.name:lower"); !ok || path != "author.name" || modifier != "lower" {
		t.Fatalf("unexpected split %q %q %t", path, modifier, ok)
	}
}
