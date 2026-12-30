package responseprojection

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestProjectionCombinesLiteralAndWildcardPathsInRequestOrder(t *testing.T) {
	input := map[string]any{
		"card":  map[string]any{"title": "abcdef", "body": "xyz123"},
		"other": map[string]any{"title": "abcdef", "body": "xyz123"},
	}
	for _, test := range []struct{ paths, title string }{
		{"*.title:excerpt(2,true),card.*:excerpt(4)", "ab.."},
		{"card.*:excerpt(4),*.title:excerpt(2,true)", "ab..."},
		{"card.title:excerpt(3),*.title:excerpt(2,true),card.*:excerpt(4)", "ab.."},
	} {
		p, err := CompileProjection(test.paths)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"card":  map[string]any{"title": test.title, "body": "xyz1"},
			"other": map[string]any{"title": "ab..."},
		}
		if got := p.Apply(input); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q = %#v, want %#v", test.paths, got, want)
		}
	}
	if input["card"].(map[string]any)["title"] != "abcdef" {
		t.Fatal("projecting a child changed the source map")
	}
}

func TestProjectionSharesPrefixesAcrossNestedArrayShapes(t *testing.T) {
	p, err := CompileProjection("expand.tags,expand.tags.id,expand.tags.name:excerpt(2,true),payload.items.id")
	if err != nil {
		t.Fatal(err)
	}
	roots := p.RootFields()
	roots[0] = "changed"
	if got := p.RootFields(); !reflect.DeepEqual(got, []string{"expand", "expand", "expand", "payload"}) {
		t.Fatalf("root order = %v", got)
	}
	child := map[string]any{"id": "alpha", "name": "<b>한글</b> 문장", "extra": true}
	want := map[string]any{"id": "alpha", "name": "한글..."}
	for _, test := range []struct{ input, want any }{
		{[]map[string]any{child, child}, []map[string]any{want, want}},
		{[]any{child, nil, []any{child}}, []any{want, nil, []any{want}}},
	} {
		result := p.Apply(map[string]any{
			"expand":  map[string]any{"tags": test.input, "owner": child},
			"payload": json.RawMessage(`{"items":[{"id":9007199254740993,"extra":2}]}`),
		})
		expected := map[string]any{
			"expand":  map[string]any{"tags": test.want},
			"payload": map[string]any{"items": []any{map[string]any{"id": json.Number("9007199254740993")}}},
		}
		if !reflect.DeepEqual(result, expected) {
			t.Fatalf("projection = %#v, want %#v", result, expected)
		}
	}
}

func TestProjectionMatchesWildcardKeyOnlyOnce(t *testing.T) {
	p, err := CompileProjection("*:excerpt(30)")
	if err != nil {
		t.Fatal(err)
	}
	got := p.Apply(map[string]any{"*": "&amp;amp;"}).(map[string]any)
	if got["*"] != "&amp;" {
		t.Fatalf("wildcard key = %q", got["*"])
	}
}

func TestProjectionRejectsDuplicateTerminalsAndInvalidPaths(t *testing.T) {
	for _, test := range []struct {
		input string
		code  ErrorCode
	}{
		{"a.b,a,a.b:excerpt(2)", ErrDuplicateField},
		{"a.*:excerpt(2), a.*", ErrDuplicateField},
		{"a..b", ErrInvalidField},
		{"a:excerpt(0)", ErrInvalidModifier},
		{strings.Repeat("x,", maximumProjectionFields) + "x", ErrInvalidField},
	} {
		_, err := CompileProjection(test.input)
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != test.code {
			t.Fatalf("CompileProjection(%q) = %v, want %s", test.input, err, test.code)
		}
	}
}
