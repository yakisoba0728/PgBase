package query

import (
	"strconv"
	"strings"
	"time"
)

// ScalarKind is the small set of values that can be evaluated without a
// database. It lets metadata endpoints share the record-filter grammar while
// keeping their authority and data source local.
type ScalarKind uint8

const (
	ScalarString ScalarKind = iota + 1
	ScalarBool
	ScalarNumber
	ScalarTime
)

// ScalarValue is one value supplied to a compiled ScalarPredicate.
type ScalarValue struct {
	String string
	Bool   bool
	Number float64
	Time   time.Time
}

// ScalarPredicate compiles a bounded record filter for in-memory metadata.
// Column bindings, typed literals and fixed LIKE patterns are resolved once.
// The evaluator retains neither the caller's schema map nor any row values.
type ScalarPredicate struct {
	match scalarMatcher
}

type scalarMatcher func(map[string]ScalarValue) bool

func CompileScalarPredicate(expression string, fields map[string]ScalarKind) (ScalarPredicate, error) {
	node, err := parseFilterRequest(expression)
	if err != nil || node == nil {
		return ScalarPredicate{}, err
	}
	match, err := compileScalarNode(node, fields)
	return ScalarPredicate{match: match}, err
}

// Evaluate reports whether values match. As before, the zero predicate matches no rows.
func (p ScalarPredicate) Evaluate(values map[string]ScalarValue) bool {
	return p.match != nil && p.match(values)
}

// ParseScalarSort accepts exactly the metadata columns available to the predicate.
// They can use mixed case and do not support record-only aliases or relations.
func ParseScalarSort(input string, fields map[string]ScalarKind) ([]SortKey, error) {
	return parseSortKeys(input, func(field string) (string, bool) {
		_, ok := fields[field]
		return field, ok
	})
}

func compileScalarNode(node filterNode, fields map[string]ScalarKind) (scalarMatcher, error) {
	switch value := node.(type) {
	case filterComparison:
		return compileScalarComparison(value, fields)
	case filterAnd:
		return compileScalarGroup(value.children, fields, false)
	case filterOr:
		return compileScalarGroup(value.children, fields, true)
	default:
		return nil, validation("filter", "invalid_filter")
	}
}

// An OR stops at the first match. An AND stops at the first mismatch.
func compileScalarGroup(children []filterNode, fields map[string]ScalarKind, disjunction bool) (scalarMatcher, error) {
	matchers := make([]scalarMatcher, len(children))
	for i, child := range children {
		match, err := compileScalarNode(child, fields)
		if err != nil {
			return nil, err
		}
		matchers[i] = match
	}
	return func(values map[string]ScalarValue) bool {
		for _, match := range matchers {
			if match(values) == disjunction {
				return disjunction
			}
		}
		return !disjunction
	}, nil
}

type scalarColumn struct {
	key   string
	kind  ScalarKind
	lower bool
}

func bindScalarColumn(fields map[string]ScalarKind, field, modifier string) (scalarColumn, error) {
	flag := modifier == "isset" || modifier == "changed"
	if flag {
		field += ":" + modifier
	}
	kind, found := fields[field]
	if !found || flag && kind != ScalarBool {
		return scalarColumn{}, validation("filter", "unknown_field")
	}
	if !flag && modifier != "" && !(modifier == "lower" && kind == ScalarString) {
		return scalarColumn{}, validation("filter", "invalid_filter")
	}
	return scalarColumn{key: field, kind: kind, lower: modifier == "lower"}, nil
}

func (c scalarColumn) read(values map[string]ScalarValue) ScalarValue {
	v := values[c.key]
	if c.lower {
		v.String = strings.ToLower(v.String)
	}
	return v
}

func compileScalarComparison(input filterComparison, fields map[string]ScalarKind) (scalarMatcher, error) {
	left, err := bindScalarColumn(fields, input.field, input.modifier)
	if err != nil {
		return nil, err
	}
	var right scalarColumn
	if input.otherField != "" {
		right, err = bindScalarColumn(fields, input.otherField, input.otherModifier)
		if err != nil || right.kind != left.kind {
			return nil, validation("filter", "unknown_field")
		}
	}
	// Any-match and ordinary operators are equivalent for scalar operands.
	op := strings.TrimPrefix(input.operator, "?")
	contains := op == "~" || op == "!~"
	if (contains && left.kind != ScalarString) || (left.kind == ScalarBool && op != "=" && op != "!=") {
		return nil, validation("filter", "invalid_filter")
	}
	var literal ScalarValue
	var pattern []rune
	if input.otherField == "" {
		literal, err = parseScalarLiteral(left.kind, input.value)
		if err != nil {
			return nil, err
		}
		if contains && !input.literalLeft {
			pattern = scalarLikePattern(literal.String)
		}
	}
	literalLeft := input.literalLeft
	return func(values map[string]ScalarValue) bool {
		a, b := left.read(values), literal
		if right.key != "" {
			b = right.read(values)
		}
		if literalLeft {
			a, b = b, a
		}
		switch left.kind {
		case ScalarString:
			if contains {
				p := pattern
				if p == nil {
					p = scalarLikePattern(b.String)
				}
				return matchLike([]rune(a.String), p) == (op == "~")
			}
			return compareScalar(a.String, b.String, op)
		case ScalarNumber:
			return compareScalar(a.Number, b.Number, op)
		case ScalarTime:
			return compareScalar(a.Time.Compare(b.Time), 0, op)
		case ScalarBool:
			return (a.Bool == b.Bool) == (op == "=")
		}
		return false
	}, nil
}

func parseScalarLiteral(kind ScalarKind, value filterLiteral) (ScalarValue, error) {
	switch {
	case kind == ScalarString && value.kind == filterLiteralString:
		return ScalarValue{String: value.text}, nil
	case kind == ScalarBool && value.kind == filterLiteralBool:
		return ScalarValue{Bool: value.bool}, nil
	case kind == ScalarNumber && value.kind == filterLiteralNumber:
		if number, err := strconv.ParseFloat(value.text, 64); err == nil {
			return ScalarValue{Number: number}, nil
		}
	case kind == ScalarTime && value.kind == filterLiteralString:
		if parsed, err := time.Parse(time.RFC3339Nano, value.text); err == nil && hasRFC3339Offset(value.text) && !parsed.IsZero() {
			return ScalarValue{Time: parsed}, nil
		}
	}
	return ScalarValue{}, validation("filter", "type_mismatch")
}

func compareScalar[T int | string | float64](left, right T, operator string) bool {
	switch operator {
	case "=":
		return left == right
	case "!=":
		return left != right
	case ">":
		return left > right
	case ">=":
		return left >= right
	case "<":
		return left < right
	case "<=":
		return left <= right
	}
	return false
}

// A pattern with no unescaped '%' is a literal substring.
func scalarLikePattern(pattern string) []rune {
	if !hasUnescapedPercent(pattern) {
		pattern = "%" + escapeLikeLiteral(pattern) + "%"
	}
	return []rune(pattern)
}

func hasUnescapedPercent(value string) bool {
	escaped := false
	for _, r := range value {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == '%' {
			return true
		}
	}
	return false
}

func escapeLikeLiteral(value string) string {
	var out strings.Builder
	escaped := false
	for _, r := range value {
		if !escaped && (r == '\\' || r == '%' || r == '_') {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
		escaped = !escaped && r == '\\'
		if r != '\\' {
			escaped = false
		}
	}
	return out.String()
}

func matchLike(value, pattern []rune) bool {
	i, j, wildcard, retry := 0, 0, -1, 0
	for i < len(value) {
		if j < len(pattern) {
			if pattern[j] == '%' {
				wildcard, retry = j, i
				j++
				continue
			}
			character, width := pattern[j], 1
			anyCharacter := character == '_'
			if character == '\\' && j+1 < len(pattern) {
				character, width, anyCharacter = pattern[j+1], 2, false
			}
			if anyCharacter || character == value[i] {
				i++
				j += width
				continue
			}
		}
		if wildcard < 0 {
			return false
		}
		// Retry only the most recent wildcard; recursive splitting is exponential.
		retry++
		i, j = retry, wildcard+1
	}
	for j < len(pattern) && pattern[j] == '%' {
		j++
	}
	return j == len(pattern)
}
