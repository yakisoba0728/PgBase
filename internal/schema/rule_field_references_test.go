package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type ruleRenameCatalog struct {
	catalog                                   Catalog
	users, posts, comments                    Collection
	name, title, meta, author, post, verified uuid.UUID
}

func newRuleRenameCatalog() ruleRenameCatalog {
	c := ruleRenameCatalog{name: uuid.New(), title: uuid.New(), meta: uuid.New(), author: uuid.New(), post: uuid.New(), verified: uuid.New()}
	c.users = Collection{ID: uuid.New(), Name: "people", Fields: []Field{{ID: c.name, Name: "name", Type: TypeText}, {ID: c.verified, Name: "verified", Type: TypeBoolean}}}
	c.posts = Collection{ID: uuid.New(), Name: "posts", Fields: []Field{
		{ID: c.title, Name: "title", Type: TypeText},
		{ID: c.meta, Name: "meta", Type: TypeJSONB},
		{ID: c.author, Name: "author", Type: TypeRelation, Relation: &RelationSpec{TargetCollectionID: c.users.ID, Cardinality: RelationSingle}},
	}}
	c.comments = Collection{ID: uuid.New(), Name: "comments", Fields: []Field{
		{ID: uuid.New(), Name: "title", Type: TypeText},
		{ID: c.post, Name: "post", Type: TypeRelation, Relation: &RelationSpec{TargetCollectionID: c.posts.ID, Cardinality: RelationSingle}},
	}}
	collections := map[string]Collection{"people": c.users, "posts": c.posts, "comments": c.comments}
	c.catalog = Catalog{Collections: collections, Incoming: buildIncomingIndex(collections)}
	return c
}

func TestRuleFieldPathsRenameOnlyResolvedSegments(t *testing.T) {
	c := newRuleRenameCatalog()
	paths := newRuleFieldPaths(c.catalog)
	paths.renamed = map[uuid.UUID]string{c.title: "headline", c.author: "writer", c.name: "display_name", c.post: "article"}
	for _, tc := range []struct {
		owner      Collection
		path, want string
	}{
		{c.posts, "title", "headline"},
		{c.posts, "title:lower", "headline:lower"},
		{c.posts, "author", "writer"},
		{c.posts, "author.name:length", "writer.display_name:length"},
		{c.posts, "author.verified", "writer.verified"},
		{c.posts, "author.id", "writer.id"},
		{c.posts, "meta.title", "meta.title"},
		{c.posts, "comments_via_post.title", "comments_via_article.title"},
		{c.posts, "__pgbase_request_body_title:isset", "__pgbase_request_body_headline:isset"},
		{c.posts, "__pgbase_request_auth_title", "__pgbase_request_auth_title"},
		{c.posts, "__pgbase_request_query_title", "__pgbase_request_query_title"},
		{c.posts, "__pgbase_function", "__pgbase_function"},
		{c.posts, "unknown.title", "unknown.title"},
		{c.comments, "title", "title"},
		{c.comments, "post.title:each", "article.headline:each"},
		{c.comments, "post.author.name", "article.writer.display_name"},
		{c.users, "@collection.posts.title", "@collection.posts.headline"},
		{c.users, "@collection.missing.title", "@collection.missing.title"},
		{c.users, "posts_via_author.title", "posts_via_writer.headline"},
		{c.users, "name", "display_name"},
		{c.users, "title", "title"},
	} {
		if got := paths.ref(tc.owner, tc.path); got != tc.want {
			t.Errorf("%s: %q -> %q, want %q", tc.owner.Name, tc.path, got, tc.want)
		}
	}
}

func TestRuleFieldPathsRewriteDocumentsAndTheirSources(t *testing.T) {
	c := newRuleRenameCatalog()
	paths := newRuleFieldPaths(c.catalog)
	paths.renamed = map[uuid.UUID]string{c.title: "headline"}
	decode := func(raw string) map[string]any {
		var document map[string]any
		if err := json.Unmarshal([]byte(raw), &document); err != nil {
			t.Fatal(err)
		}
		return document
	}
	document := decode(`{
		"list":{"op":"all","binding":"catalog","expression":"title:lower = 'title' && title = meta.title","args":[{"op":"eq","field":"title:lower","value":"title"},{"op":"eq","field":"title","otherField":"meta.title"}]},
		"view":{"op":"lt","field":"__pgbase_function","function":{"name":"geoDistance","args":[{"field":"title"}]},"value":1,"pocketbase":"legacy title"},
		"create":{"op":"eq","field":"meta.x","value":"title","expression":"meta.x = 'title'"},
		"update":{"op":"allow"},"delete":{"op":"deny"}}`)
	var offered []string
	parser := func(source string, rewrite func(string) string) (string, json.RawMessage, bool) {
		if source == "legacy title" {
			// A source that re-parses to other paths than the rewritten AST is not kept.
			return "legacy headline", json.RawMessage(`{"op":"eq","field":"other","value":1}`), true
		}
		offered = append(offered, rewrite("title:lower"), rewrite("title"), rewrite("meta.title"))
		return "headline:lower = 'title' && headline = meta.title", json.RawMessage(`{"op":"all","args":[{"op":"eq","field":"headline:lower","value":"title"},{"op":"eq","field":"headline","otherField":"meta.title"}]}`), true
	}
	if !paths.document(c.posts, document, parser) {
		t.Fatal("document rename reported no change")
	}
	want := decode(`{
		"list":{"op":"all","binding":"catalog","expression":"headline:lower = 'title' && headline = meta.title","args":[{"op":"eq","field":"headline:lower","value":"title"},{"op":"eq","field":"headline","otherField":"meta.title"}]},
		"view":{"op":"lt","field":"__pgbase_function","function":{"name":"geoDistance","args":[{"field":"headline"}]},"value":1,"binding":"catalog"},
		"create":{"op":"eq","field":"meta.x","value":"title","expression":"meta.x = 'title'"},
		"update":{"op":"allow"},"delete":{"op":"deny"}}`)
	if !reflect.DeepEqual(document, want) {
		got, _ := json.Marshal(document)
		t.Fatalf("renamed document = %s", got)
	}
	if strings.Join(offered, ",") != "headline:lower,headline,meta.title" {
		t.Fatalf("paths offered to the parser = %v", offered)
	}

	// Without a parser the stale source is dropped and the typed AST kept.
	document = decode(`{"list":{"op":"eq","field":"title","value":"x","expression":"title = 'x'"}}`)
	paths.document(c.posts, document, nil)
	if !reflect.DeepEqual(document, decode(`{"list":{"op":"eq","field":"headline","value":"x"}}`)) {
		t.Fatalf("renamed document without a parser = %#v", document)
	}
}

func TestDroppedRuleFieldsAreFoundThroughEveryPath(t *testing.T) {
	c := newRuleRenameCatalog()
	paths := newRuleFieldPaths(c.catalog)
	paths.removed[c.name] = true
	for _, tc := range []struct {
		owner Collection
		rule  string
		hit   bool
	}{
		{c.users, `{"op":"eq","field":"name","value":"x"}`, true},
		{c.posts, `{"op":"any","args":[{"op":"allow"},{"op":"eq","field":"author.name:lower","value":"x"}]}`, true},
		{c.comments, `{"op":"eq","field":"title","otherField":"@collection.people.name"}`, true},
		{c.posts, `{"op":"eq","field":"meta.name","value":"x"}`, false},
		{c.posts, `{"op":"eq","field":"__pgbase_request_auth_name","value":"x"}`, false},
	} {
		var node map[string]any
		if err := json.Unmarshal([]byte(tc.rule), &node); err != nil {
			t.Fatal(err)
		}
		paths.hits = nil
		// A drop check only reports; it never rewrites the rule.
		if paths.rule(tc.owner, node) || (len(paths.hits) > 0) != tc.hit {
			t.Errorf("%s %s: hits=%v want hit=%t", tc.owner.Name, tc.rule, paths.hits, tc.hit)
		}
	}
}
