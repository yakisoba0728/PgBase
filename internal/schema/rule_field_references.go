package schema

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
)

const ruleRequestBodyPrefix = "__pgbase_request_body_"

var ruleActions = []string{"list", "view", "create", "update", "delete"}

// ruleFieldPaths resolves stored rule paths against the catalog as it was
// before a field change, segment by segment as the rule resolver does: owner
// fields, relation hops, `<collection>_via_<field>` back-relations and
// @collection.<name>. roots. A segment is renamed, or reported as removed,
// only where it resolves to one of the changed field ids, so a JSON key, a
// literal or another collection's field of the same name is never touched.
type ruleFieldPaths struct {
	catalog Catalog
	byID    map[uuid.UUID]Collection
	renamed map[uuid.UUID]string
	removed map[uuid.UUID]bool
	hits    []string
}

func newRuleFieldPaths(catalog Catalog) *ruleFieldPaths {
	byID := make(map[uuid.UUID]Collection, len(catalog.Collections))
	for _, collection := range catalog.Collections {
		byID[collection.ID] = collection
	}
	return &ruleFieldPaths{catalog: catalog, byID: byID, renamed: map[uuid.UUID]string{}, removed: map[uuid.UUID]bool{}}
}

// ref rewrites one persisted rule operand of a rule owned by owner.
func (r *ruleFieldPaths) ref(owner Collection, value string) string {
	if rest, ok := strings.CutPrefix(value, ruleRequestBodyPrefix); ok {
		return ruleRequestBodyPrefix + r.path(owner, rest)
	}
	// Other request values, auth values and the function marker name no field.
	if strings.HasPrefix(value, "__pgbase_") {
		return value
	}
	if rest, ok := strings.CutPrefix(value, "@collection."); ok {
		name, path, found := strings.Cut(rest, ".")
		collection, exists := r.catalog.Collections[name]
		if !found || !exists {
			return value
		}
		return "@collection." + name + "." + r.path(collection, path)
	}
	return r.path(owner, value)
}

func (r *ruleFieldPaths) path(root Collection, path string) string {
	segments := strings.Split(path, ".")
	last := len(segments) - 1
	suffix := ""
	if name, modifier, ok := strings.Cut(segments[last], ":"); ok {
		segments[last], suffix = name, ":"+modifier
	}
	current := root
	for index, segment := range segments {
		if segment == "id" || segment == "created_at" || segment == "updated_at" {
			break
		}
		if field, ok := ruleFieldNamed(current, segment); ok {
			r.visit(field)
			if name, renamed := r.renamed[field.ID]; renamed {
				segments[index] = name
			}
			// After any other field the remaining segments are JSON keys or
			// geo point parts, never field names.
			if field.Type != TypeRelation || field.Relation == nil {
				break
			}
			target, exists := r.byID[field.Relation.TargetCollectionID]
			if !exists {
				break
			}
			current = target
			continue
		}
		source, field, ok := r.backRelation(current, segment)
		if !ok {
			break
		}
		r.visit(field)
		if name, renamed := r.renamed[field.ID]; renamed {
			segments[index] = source.Name + "_via_" + name
		}
		current = source
	}
	return strings.Join(segments, ".") + suffix
}

func (r *ruleFieldPaths) visit(field Field) {
	if r.removed[field.ID] && !slices.Contains(r.hits, field.Name) {
		r.hits = append(r.hits, field.Name)
	}
}

func ruleFieldNamed(collection Collection, name string) (Field, bool) {
	for _, field := range collection.Fields {
		if field.Name == name {
			return field, true
		}
	}
	return Field{}, false
}

func (r *ruleFieldPaths) backRelation(target Collection, segment string) (Collection, Field, bool) {
	for _, ref := range r.catalog.Incoming[target.ID] {
		source, ok := r.byID[ref.SourceCollectionID]
		if !ok {
			continue
		}
		for _, field := range source.Fields {
			if field.ID == ref.SourceFieldID && segment == source.Name+"_via_"+field.Name {
				return source, field, true
			}
		}
	}
	return Collection{}, Field{}, false
}

// rule rewrites the operands of one decoded rule node and its children.
func (r *ruleFieldPaths) rule(owner Collection, node map[string]any) bool {
	changed := false
	rewrite := func(holder map[string]any, key string) {
		text, ok := holder[key].(string)
		if !ok || text == "" {
			return
		}
		if replaced := r.ref(owner, text); replaced != text {
			holder[key] = replaced
			changed = true
		}
	}
	rewrite(node, "field")
	rewrite(node, "otherField")
	if function, ok := node["function"].(map[string]any); ok {
		args, _ := function["args"].([]any)
		for _, arg := range args {
			if holder, ok := arg.(map[string]any); ok {
				rewrite(holder, "field")
			}
		}
	}
	args, _ := node["args"].([]any)
	for _, arg := range args {
		if child, ok := arg.(map[string]any); ok && r.rule(owner, child) {
			changed = true
		}
	}
	return changed
}

// rulePaths lists a decoded rule's operand paths in a fixed order.
func rulePaths(node map[string]any) []string {
	paths := []string{}
	for _, key := range []string{"field", "otherField"} {
		if text, ok := node[key].(string); ok && text != "" {
			paths = append(paths, text)
		}
	}
	if function, ok := node["function"].(map[string]any); ok {
		args, _ := function["args"].([]any)
		for _, arg := range args {
			if holder, ok := arg.(map[string]any); ok {
				if text, ok := holder["field"].(string); ok && text != "" {
					paths = append(paths, text)
				}
			}
		}
	}
	args, _ := node["args"].([]any)
	for _, arg := range args {
		if child, ok := arg.(map[string]any); ok {
			paths = append(paths, rulePaths(child)...)
		}
	}
	return paths
}

// document applies the renames to one stored rules document. An action whose
// AST changed gets its source text rewritten through the rule parser; when no
// parser is installed, or the rewritten text does not parse to the rewritten
// AST's paths, the text is dropped rather than left naming the old field, and
// the rule is shown and kept as its typed AST.
func (r *ruleFieldPaths) document(owner Collection, document map[string]any, source RuleSourceRewriter) bool {
	changed := false
	for _, action := range ruleActions {
		node, ok := document[action].(map[string]any)
		if !ok || !r.rule(owner, node) {
			continue
		}
		changed = true
		for _, key := range []string{"expression", "pocketbase"} {
			text, ok := node[key].(string)
			if !ok {
				continue
			}
			if replaced, ok := r.source(owner, node, text, source); ok {
				node[key] = replaced
				continue
			}
			delete(node, key)
			// A historical source key also selected the catalog binding on decode.
			if _, bound := node["binding"]; key == "pocketbase" && !bound {
				node["binding"] = "catalog"
			}
		}
	}
	return changed
}

func (r *ruleFieldPaths) source(owner Collection, node map[string]any, text string, source RuleSourceRewriter) (string, bool) {
	if source == nil {
		return "", false
	}
	replaced, raw, ok := source(text, func(path string) string { return r.ref(owner, path) })
	if !ok {
		return "", false
	}
	var reparsed map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&reparsed) != nil || !slices.Equal(rulePaths(reparsed), rulePaths(node)) {
		return "", false
	}
	return replaced, true
}

// renameRuleFieldReferences rewrites every collection's stored rules for
// field renames (field id -> new name). It runs before the field metadata
// changes, so the catalog it reads still holds the old field names.
func (s *Store) renameRuleFieldReferences(ctx context.Context, renamed map[uuid.UUID]string) error {
	catalog, err := s.ReadCatalog(ctx, 0)
	if err != nil {
		return err
	}
	paths := newRuleFieldPaths(catalog)
	paths.renamed = renamed
	type changedRule struct {
		collectionID uuid.UUID
		rules        []byte
	}
	changed := []changedRule{}
	err = eachStoredRuleDocument(ctx, s.db, paths, func(owner Collection, document map[string]any) error {
		if !paths.document(owner, document, s.ruleSource) {
			return nil
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			return err
		}
		changed = append(changed, changedRule{collectionID: owner.ID, rules: encoded})
		return nil
	}, " for update")
	if err != nil {
		return err
	}
	for _, rule := range changed {
		if _, err := s.db.Exec(ctx, `update pgbase_meta.collection_rules set rules=$2::jsonb,revision=revision+1,updated_at=clock_timestamp() where collection_id=$1`, rule.collectionID, rule.rules); err != nil {
			return fmt.Errorf("rename rule field references: %w", err)
		}
	}
	return nil
}

func eachStoredRuleDocument(ctx context.Context, db database.DBTX, paths *ruleFieldPaths, visit func(Collection, map[string]any) error, lock string) error {
	rows, err := db.Query(ctx, `select collection_id,rules from pgbase_meta.collection_rules order by collection_id`+lock)
	if err != nil {
		return fmt.Errorf("read collection rules: %w", err)
	}
	type stored struct {
		owner Collection
		raw   []byte
	}
	documents := []stored{}
	for rows.Next() {
		var id uuid.UUID
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		if owner, ok := paths.byID[id]; ok {
			documents = append(documents, stored{owner: owner, raw: raw})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, document := range documents {
		var decoded map[string]any
		decoder := json.NewDecoder(bytes.NewReader(document.raw))
		decoder.UseNumber()
		if decoder.Decode(&decoded) != nil {
			return ErrCatalogInvalid
		}
		if err := visit(document.owner, decoded); err != nil {
			return err
		}
	}
	return nil
}

// refuseDroppedRuleFields refuses a collection update that drops a field a
// stored rule still reads, in this or another collection's policy, as a
// collection that relations target is kept: the policy would otherwise stop
// compiling and every request it guards would fail. Each detail names the
// rule (`collections.<name>.rules.<action>`).
func refuseDroppedRuleFields(ctx context.Context, db database.DBTX, catalog Catalog, current, next Collection) error {
	kept := make(map[uuid.UUID]bool, len(next.Fields))
	for _, field := range next.Fields {
		kept[field.ID] = true
	}
	paths := newRuleFieldPaths(catalog)
	for _, field := range current.Fields {
		if !kept[field.ID] {
			paths.removed[field.ID] = true
		}
	}
	if len(paths.removed) == 0 {
		return nil
	}
	refusal := &ValidationError{}
	err := eachStoredRuleDocument(ctx, db, paths, func(owner Collection, document map[string]any) error {
		for _, action := range ruleActions {
			node, ok := document[action].(map[string]any)
			if !ok {
				continue
			}
			paths.hits = nil
			paths.rule(owner, node)
			if len(paths.hits) > 0 {
				refusal.Details = append(refusal.Details, ValidationDetail{Field: "collections." + owner.Name + ".rules." + action, Code: "rule_references_field"})
			}
		}
		return nil
	}, "")
	if err != nil || len(refusal.Details) == 0 {
		return err
	}
	return refusal
}
