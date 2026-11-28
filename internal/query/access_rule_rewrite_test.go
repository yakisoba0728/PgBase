package query

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRewriteAccessRuleSourceRenamesOnlyRecordPaths(t *testing.T) {
	seen := []string{}
	rename := func(path string) string {
		seen = append(seen, path)
		replacer := strings.NewReplacer("title", "headline", "author", "writer", "@collection.teams.", "@collection.squads.")
		return replacer.Replace(path)
	}
	source := `title:lower = 'title' && author.title != "title" && @collection.teams.title ?= @request.auth.id && @request.body.title:isset = true && @request.query.title = title && score > -2.5 && geoDistance(lon, lat, 1, 2) < 10 && created_at > @now`
	got, raw, ok := RewriteAccessRuleSource(source, rename)
	if !ok {
		t.Fatalf("rewrite refused %q", source)
	}
	want := `headline:lower = 'title' && writer.headline != "title" && @collection.squads.headline ?= @request.auth.id && @request.body.headline:isset = true && @request.query.title = headline && score > -2.5 && geoDistance(lon, lat, 1, 2) < 10 && created_at > @now`
	if got != want {
		t.Fatalf("rewritten source\n got %s\nwant %s", got, want)
	}
	wantSeen := []string{"title:lower", "author.title", "@collection.teams.title", "__pgbase_request_body_title:isset", "title", "score", "lon", "lat", "created_at"}
	if strings.Join(seen, ",") != strings.Join(wantSeen, ",") {
		t.Fatalf("paths offered = %v", seen)
	}
	reparsed, err := ParseAccessRule(want)
	if err != nil {
		t.Fatal(err)
	}
	reparsed.Expression = nil
	expected, _ := json.Marshal(reparsed)
	var gotRule, wantRule map[string]any
	if json.Unmarshal(raw, &gotRule) != nil || json.Unmarshal(expected, &wantRule) != nil {
		t.Fatal("rule JSON did not decode")
	}
	// Time macros resolve on every parse; only the shape is compared.
	if len(gotRule["args"].([]any)) != len(wantRule["args"].([]any)) || gotRule["args"].([]any)[0].(map[string]any)["field"] != "headline:lower" {
		t.Fatalf("re-parsed rule = %s", raw)
	}
	if _, has := gotRule["expression"]; has {
		t.Fatalf("re-parsed rule keeps its source: %s", raw)
	}
}

func TestRewriteAccessRuleSourceRefusesUnparsableSources(t *testing.T) {
	keep := func(path string) string { return path }
	for _, source := range []string{"title = 'open", "title =", "&& title = 1"} {
		if _, _, ok := RewriteAccessRuleSource(source, keep); ok {
			t.Fatalf("rewrite accepted %q", source)
		}
	}
	if _, _, ok := RewriteAccessRuleSource("title = 1", func(string) string { return "bad path!" }); ok {
		t.Fatal("rewrite accepted a result that does not parse")
	}
}
