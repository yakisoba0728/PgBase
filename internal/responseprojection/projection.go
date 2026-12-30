package responseprojection

import (
	"bytes"
	"cmp"
	"encoding/json"
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type ErrorCode string

const (
	ErrInvalidField    ErrorCode = "invalid_field"
	ErrDuplicateField  ErrorCode = "duplicate_field"
	ErrInvalidModifier ErrorCode = "invalid_modifier"
)

type Error struct{ Code ErrorCode }

func (e *Error) Error() string     { return string(e.Code) }
func invalid(code ErrorCode) error { return &Error{Code: code} }

const maximumProjectionFields = 100

type projectionModifier struct {
	max      int
	ellipsis bool
}

type projectionField struct {
	path     []string
	modifier *projectionModifier
}

// Each path prefix is shared by all of its descendants. A node can be
// selected directly and also have children, as in "profile,profile.name".
type projectionNode struct {
	children map[string]*projectionNode
	modifier *projectionModifier
	// A terminal's one-based position preserves the order of overlapping
	// wildcard and literal modifiers. Zero marks a prefix only.
	position int
}

// Projection is a compiled PocketBase-style response picker. It is schema
// independent so all response surfaces can share it after visibility filtering.
type Projection struct {
	root  projectionNode
	roots []string
}

// CompileProjection compiles comma-separated dot paths, wildcards and terminal
// :excerpt(max, withEllipsis?) modifiers. Empty input is an identity projection.
func CompileProjection(requested string) (Projection, error) {
	if requested == "" {
		return Projection{}, nil
	}
	parts, err := splitProjectionFields(requested)
	if err != nil || len(parts) > maximumProjectionFields {
		return Projection{}, invalid(ErrInvalidField)
	}
	result := Projection{roots: make([]string, len(parts))}
	for index, raw := range parts {
		field, err := parseProjectionField(strings.TrimSpace(raw))
		if err != nil {
			return Projection{}, err
		}
		result.roots[index] = field.path[0]
		node := &result.root
		for _, segment := range field.path {
			if node.children == nil {
				node.children = make(map[string]*projectionNode)
			}
			if node.children[segment] == nil {
				node.children[segment] = &projectionNode{}
			}
			node = node.children[segment]
		}
		if node.position != 0 {
			return Projection{}, invalid(ErrDuplicateField)
		}
		node.position, node.modifier = index+1, field.modifier
	}
	return result, nil
}

func splitProjectionFields(input string) ([]string, error) {
	var parts []string
	start, depth := 0, 0
	for index, current := range input {
		switch current {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, invalid(ErrInvalidField)
			}
		case ',':
			if depth == 0 {
				parts = append(parts, input[start:index])
				start = index + 1
			}
		}
	}
	if depth != 0 {
		return nil, invalid(ErrInvalidField)
	}
	return append(parts, input[start:]), nil
}

func parseProjectionField(raw string) (projectionField, error) {
	if raw == "" {
		return projectionField{}, invalid(ErrInvalidField)
	}
	pathText := raw
	var modifier *projectionModifier
	if index := strings.IndexByte(raw, ':'); index >= 0 {
		pathText = raw[:index]
		expression := strings.TrimSpace(raw[index+1:])
		if !strings.HasPrefix(expression, "excerpt(") || !strings.HasSuffix(expression, ")") {
			return projectionField{}, invalid(ErrInvalidModifier)
		}
		args := strings.Split(strings.TrimSuffix(strings.TrimPrefix(expression, "excerpt("), ")"), ",")
		if len(args) < 1 || len(args) > 2 {
			return projectionField{}, invalid(ErrInvalidModifier)
		}
		max, err := strconv.Atoi(strings.TrimSpace(args[0]))
		if err != nil || max <= 0 {
			return projectionField{}, invalid(ErrInvalidModifier)
		}
		modifier = &projectionModifier{max: max}
		if len(args) == 2 {
			switch strings.ToLower(strings.TrimSpace(args[1])) {
			case "true", "t", "1", "yes", "on":
				modifier.ellipsis = true
			}
		}
	}
	path := strings.Split(strings.TrimSpace(pathText), ".")
	for _, segment := range path {
		if segment == "" || strings.ContainsAny(segment, "():,") {
			return projectionField{}, invalid(ErrInvalidField)
		}
	}
	return projectionField{path: path, modifier: modifier}, nil
}

// Apply returns a caller-owned JSON-shaped projection. Missing paths are ignored.
func (p Projection) Apply(value any) any {
	if p.Empty() {
		return value
	}
	return projectionLevel{&p.root}.apply(value)
}

func (p Projection) Empty() bool { return len(p.roots) == 0 }

func (p Projection) RootFields() []string {
	result := make([]string, len(p.roots))
	copy(result, p.roots)
	return result
}

// Several paths can reach the same child through wildcards. Keep only the
// matching branches for this depth, and reuse them for all array elements.
type projectionLevel []*projectionNode

func (level projectionLevel) apply(value any) any {
	switch current := value.(type) {
	case json.RawMessage:
		var decoded any
		decoder := json.NewDecoder(bytes.NewReader(current))
		decoder.UseNumber()
		if decoder.Decode(&decoded) != nil {
			return nil
		}
		return level.apply(decoded)
	case map[string]any:
		return level.projectMap(current)
	case []map[string]any:
		result := make([]map[string]any, len(current))
		for i := range current {
			result[i] = level.projectMap(current[i])
		}
		return result
	case []any:
		result := make([]any, len(current))
		for i := range current {
			result[i] = level.apply(current[i])
		}
		return result
	default:
		return value
	}
}

func (level projectionLevel) projectMap(current map[string]any) map[string]any {
	result := make(map[string]any)
	for key, child := range current {
		// A literal and a wildcard cover the common case without allocating
		// a full list of candidate paths for every record field.
		var pair [2]*projectionNode
		matches := projectionLevel(pair[:0])
		for _, parent := range level {
			if node := parent.children[key]; node != nil {
				matches = append(matches, node)
			}
			if wildcard := parent.children["*"]; key != "*" && wildcard != nil {
				matches = append(matches, wildcard)
			}
		}
		if len(matches) == 0 {
			continue
		}
		if len(matches) > 1 {
			slices.SortFunc(matches, func(a, b *projectionNode) int { return cmp.Compare(a.position, b.position) })
		}
		nested := false
		for _, node := range matches {
			child = applyProjectionModifier(child, node.modifier)
			nested = nested || len(node.children) != 0
		}
		if nested {
			child = matches.apply(child)
		}
		result[key] = child
	}
	return result
}

var (
	projectionExcludedHTML = regexp.MustCompile(`(?is)<(?:script|style|head|iframe|embed|applet|object|svg|picture|dialog|template|button|form|textarea|select|option)\b[^>]*>.*?</(?:script|style|head|iframe|embed|applet|object|svg|picture|dialog|template|button|form|textarea|select|option)\s*>|<(?:img|input|embed)\b[^>]*?/?>`)
	projectionHTMLTag      = regexp.MustCompile(`(?s)<[^>]*>`)
	projectionWhitespace   = regexp.MustCompile(`\s+`)
)

func applyProjectionModifier(value any, modifier *projectionModifier) any {
	if modifier == nil {
		return value
	}
	text, ok := value.(string)
	if !ok {
		return value
	}
	text = projectionExcludedHTML.ReplaceAllString(text, " ")
	text = projectionHTMLTag.ReplaceAllString(text, " ")
	text = strings.TrimSpace(projectionWhitespace.ReplaceAllString(html.UnescapeString(text), " "))
	runes := []rune(text)
	if len(runes) <= modifier.max {
		return text
	}
	text = strings.TrimRightFunc(string(runes[:modifier.max]), unicode.IsSpace)
	if modifier.ellipsis {
		text += "..."
	}
	return text
}
