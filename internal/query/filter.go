package query

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/cursor"
	"github.com/yakisoba0728/PgBase/internal/fieldvalue"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	maximumFilterBytes   = 4096
	maximumFilterNodes   = 100
	maximumSortKeys      = 8
	systemFieldID        = "id"
	systemFieldCreatedAt = "created_at"
	systemFieldUpdatedAt = "updated_at"
)

type filterNode interface{ isFilterNode() }

type filterComparison struct {
	field           string
	modifier        string
	otherField      string
	otherModifier   string
	operator        string
	value           filterLiteral
	literalLeft     bool
	percentWildcard bool
	// pocketBase marks a compat=pocketbase comparison: a path through a
	// multi-valued relation then matches every related record unless the
	// operator carries the ? (any-match) prefix.
	pocketBase bool
	function   *filterFunction
}

type filterFunction struct {
	name string
	args []filterOperand
}

type filterAnd struct{ children []filterNode }

type filterOr struct{ children []filterNode }

func (filterComparison) isFilterNode() {}
func (filterAnd) isFilterNode()        {}
func (filterOr) isFilterNode()         {}

type filterLiteralKind int

const (
	filterLiteralString filterLiteralKind = iota
	filterLiteralNumber
	filterLiteralBool
	filterLiteralNull
)

type filterLiteral struct {
	kind  filterLiteralKind
	text  string
	bool  bool
	macro string
}

type SortKey = cursor.SortKey

type filterParser struct {
	input string
	pos   int
	nodes int
}

func parseFilter(input string) (filterNode, error) {
	node, _, err := parseFilterAt(input)
	return node, err
}

// parseFilterAt also returns the byte offset where a failed parse stopped.
func parseFilterAt(input string) (filterNode, int, error) {
	if len(input) > maximumFilterBytes {
		return nil, 0, validation("filter", "filter_too_complex")
	}
	parser := &filterParser{input: input}
	node, err := parser.parseOr()
	if err != nil {
		return nil, parser.pos, err
	}
	if parser.pos != len(parser.input) {
		return nil, parser.pos, validation("filter", "invalid_filter")
	}
	return node, 0, nil
}

func (p *filterParser) parseOr() (filterNode, error) {
	children := []filterNode{}
	for {
		node, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		children = append(children, node)
		if !p.consumeKeyword("||") {
			break
		}
	}
	if len(children) == 1 {
		return children[0], nil
	}
	if err := p.countNode(); err != nil {
		return nil, err
	}
	return filterOr{children: children}, nil
}

func (p *filterParser) parseAnd() (filterNode, error) {
	children := []filterNode{}
	for {
		node, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		children = append(children, node)
		if !p.consumeKeyword("&&") {
			break
		}
	}
	if len(children) == 1 {
		return children[0], nil
	}
	if err := p.countNode(); err != nil {
		return nil, err
	}
	return filterAnd{children: children}, nil
}

func (p *filterParser) parsePrimary() (filterNode, error) {
	if err := p.countNode(); err != nil {
		return nil, err
	}
	p.skipSpaces()
	if p.consumeKeyword("(") {
		node, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if !p.consumeKeyword(")") {
			return nil, validation("filter", "invalid_filter")
		}
		return node, nil
	}
	left, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	p.skipSpaces()
	operator, ok := p.consumeOperator()
	if !ok {
		return nil, validation("filter", "invalid_filter")
	}
	p.skipSpaces()
	right, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	return p.buildComparison(left, operator, right)
}

func (p *filterParser) buildComparison(left filterOperand, operator string, right filterOperand) (filterNode, error) {
	switch {
	case left.function != nil && right.field == "" && right.function == nil:
		return filterComparison{function: left.function, operator: operator, value: right.literal}, nil
	case left.function != nil || right.function != nil:
		return nil, validation("filter", "invalid_filter")
	case left.field != "" && right.field != "":
		return filterComparison{field: left.field, modifier: left.modifier, otherField: right.field, otherModifier: right.modifier, operator: operator}, nil
	case left.field != "" && right.field == "":
		return filterComparison{field: left.field, modifier: left.modifier, operator: operator, value: right.literal}, nil
	case left.field == "" && right.field != "":
		baseOperator := strings.TrimPrefix(operator, "?")
		return filterComparison{field: right.field, modifier: right.modifier, operator: flipComparisonOperator(operator), value: left.literal, literalLeft: baseOperator == "~" || baseOperator == "!~"}, nil
	default:
		return nil, validation("filter", "invalid_filter")
	}
}

func flipComparisonOperator(operator string) string {
	prefix := ""
	if strings.HasPrefix(operator, "?") {
		prefix, operator = "?", strings.TrimPrefix(operator, "?")
	}
	switch operator {
	case ">":
		return prefix + "<"
	case ">=":
		return prefix + "<="
	case "<":
		return prefix + ">"
	case "<=":
		return prefix + ">="
	default:
		return prefix + operator
	}
}

type filterOperand struct {
	field, modifier string
	literal         filterLiteral
	function        *filterFunction
}

func (p *filterParser) parseOperand() (filterOperand, error) {
	p.skipSpaces()
	if p.pos >= len(p.input) {
		return filterOperand{}, validation("filter", "invalid_filter")
	}
	switch current := p.input[p.pos]; {
	case current == '\'' || current == '"':
		text, ok := p.consumeString()
		if !ok {
			return filterOperand{}, validation("filter", "invalid_filter")
		}
		return filterOperand{literal: filterLiteral{kind: filterLiteralString, text: text}}, nil
	case current == '-' || (current >= '0' && current <= '9'):
		number, ok := p.consumeNumber()
		if !ok {
			return filterOperand{}, validation("filter", "invalid_filter")
		}

		return filterOperand{literal: filterLiteral{kind: filterLiteralNumber, text: number}}, nil
	default:
		word, ok := p.consumeWord()
		if !ok {
			return filterOperand{}, validation("filter", "invalid_filter")
		}
		p.skipSpaces()
		if (word == "geoDistance" || word == "strftime") && p.consumeKeyword("(") {
			args := []filterOperand{}
			for {
				p.skipSpaces()
				if p.consumeKeyword(")") {
					break
				}
				arg, err := p.parseOperand()
				if err != nil {
					return filterOperand{}, err
				}
				args = append(args, arg)
				if len(args) > 10 {
					return filterOperand{}, validation("filter", "filter_too_complex")
				}
				p.skipSpaces()
				if p.consumeKeyword(")") {
					break
				}
				if !p.consumeKeyword(",") {
					return filterOperand{}, validation("filter", "invalid_filter")
				}
			}
			return filterOperand{function: &filterFunction{name: word, args: args}}, nil
		}
		switch word {
		case "true":
			return filterOperand{literal: filterLiteral{kind: filterLiteralBool, bool: true}}, nil
		case "false":
			return filterOperand{literal: filterLiteral{kind: filterLiteralBool}}, nil
		case "null":
			return filterOperand{literal: filterLiteral{kind: filterLiteralNull}}, nil
		}
		if strings.HasPrefix(word, "@") {
			if strings.HasPrefix(word, "@collection.") {
				return filterOperand{field: word}, nil
			}
			literal, ok := filterTimeMacro(word, time.Now().UTC())
			if !ok {
				return filterOperand{}, validation("filter", "invalid_filter")
			}
			return filterOperand{literal: literal}, nil
		}
		field, modifier, ok := fieldvalue.SplitFilterModifier(word)
		if !ok {
			return filterOperand{}, validation("filter", "invalid_filter")
		}
		return filterOperand{field: field, modifier: modifier}, nil
	}
}

func (p *filterParser) consumeKeyword(keyword string) bool {
	p.skipSpaces()
	if strings.HasPrefix(p.input[p.pos:], keyword) {
		p.pos += len(keyword)
		return true
	}
	return false
}

func (p *filterParser) consumeOperator() (string, bool) {
	for _, operator := range []string{"?!~", "?!=", "?>=", "?<=", "?=", "?~", "?>", "?<", "!=", "!~", ">=", "<=", "=", ">", "<", "~"} {
		if strings.HasPrefix(p.input[p.pos:], operator) {
			p.pos += len(operator)
			return operator, true
		}
	}
	return "", false
}

func (p *filterParser) consumeString() (string, bool) {
	start, quote := p.pos, p.input[p.pos]
	p.pos++
	var builder strings.Builder
	for p.pos < len(p.input) {
		current := p.input[p.pos]
		if current == quote {
			if quote == '\'' && p.pos+1 < len(p.input) && p.input[p.pos+1] == '\'' {
				builder.WriteByte('\'')
				p.pos += 2
				continue
			}
			p.pos++
			if quote == '"' {
				var value string
				if json.Unmarshal([]byte(p.input[start:p.pos]), &value) != nil {
					return "", false
				}
				return value, true
			}
			return builder.String(), true
		}
		if quote == '"' && current == '\\' {
			p.pos++
			if p.pos == len(p.input) {
				return "", false
			}
		}
		builder.WriteByte(current)
		p.pos++
	}
	return "", false
}

func (p *filterParser) consumeNumber() (string, bool) {
	start := p.pos
	if p.input[p.pos] == '-' {
		p.pos++
	}
	digits := 0
	for p.pos < len(p.input) && p.input[p.pos] >= '0' && p.input[p.pos] <= '9' {
		p.pos++
		digits++
	}
	if digits == 0 {
		return "", false
	}
	if p.pos < len(p.input) && p.input[p.pos] == '.' {
		p.pos++
		fraction := 0
		for p.pos < len(p.input) && p.input[p.pos] >= '0' && p.input[p.pos] <= '9' {
			p.pos++
			fraction++
		}
		if fraction == 0 {
			return "", false
		}
	}
	if p.pos < len(p.input) && isWordByte(p.input[p.pos]) {
		return "", false
	}
	return p.input[start:p.pos], true
}

func (p *filterParser) consumeWord() (string, bool) {
	start := p.pos
	for p.pos < len(p.input) && (isWordByte(p.input[p.pos]) || p.input[p.pos] == '.' || p.input[p.pos] == ':' || (p.input[p.pos] == '@' && p.pos == start)) {
		p.pos++
	}
	if p.pos == start {
		return "", false
	}
	return p.input[start:p.pos], true
}

func filterTimeMacro(name string, now time.Time) (filterLiteral, bool) {
	now = now.UTC()
	date := func(v time.Time) filterLiteral {
		return filterLiteral{kind: filterLiteralString, text: v.Format(time.RFC3339Nano), macro: name}
	}
	switch name {
	case "@now":
		return date(now), true
	case "@yesterday":
		return date(now.AddDate(0, 0, -1)), true
	case "@tomorrow":
		return date(now.AddDate(0, 0, 1)), true
	case "@todayStart":
		return date(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)), true
	case "@todayEnd":
		return date(time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, int(999*time.Millisecond), time.UTC)), true
	case "@monthStart":
		return date(time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)), true
	case "@monthEnd":
		return date(time.Date(now.Year(), now.Month()+1, 0, 23, 59, 59, int(999*time.Millisecond), time.UTC)), true
	case "@yearStart":
		return date(time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC)), true
	case "@yearEnd":
		return date(time.Date(now.Year(), 12, 31, 23, 59, 59, int(999*time.Millisecond), time.UTC)), true
	}
	numbers := map[string]int{"@second": now.Second(), "@minute": now.Minute(), "@hour": now.Hour(), "@day": now.Day(), "@month": int(now.Month()), "@weekday": int(now.Weekday()), "@year": now.Year()}
	value, ok := numbers[name]
	if !ok {
		return filterLiteral{}, false
	}
	return filterLiteral{kind: filterLiteralNumber, text: strconv.Itoa(value), macro: name}, true
}
func (p *filterParser) skipSpaces() {
	for p.pos < len(p.input) && (p.input[p.pos] == ' ' || p.input[p.pos] == '\t' || p.input[p.pos] == '\n' || p.input[p.pos] == '\r') {
		p.pos++
	}
}

func (p *filterParser) countNode() error {
	p.nodes++
	if p.nodes > maximumFilterNodes {
		return validation("filter", "filter_too_complex")
	}
	return nil
}

func isWordByte(current byte) bool {
	return current == '_' || (current >= 'a' && current <= 'z') || (current >= 'A' && current <= 'Z') || (current >= '0' && current <= '9')
}

func parseSort(input string) ([]SortKey, error) {
	return parseSortKeys(input, func(field string) (string, bool) {
		if field == "@rowid" {
			// PostgreSQL has no SQLite rowid. The compatibility adapter gives
			// this token the documented durable internal-id ordering instead.
			return internalRowIDSort, true
		}
		return field, field == "@random" || field == internalRowIDSort || validSortFieldName(field)
	})
}

func parseSortKeys(input string, resolve func(string) (string, bool)) ([]SortKey, error) {
	if input == "" {
		return nil, nil
	}
	if len(input) > 64*(maximumSortKeys+1) {
		return nil, validation("sort", "invalid_sort")
	}
	segments := strings.Split(input, ",")
	if len(segments) > maximumSortKeys {
		return nil, validation("sort", "invalid_sort")
	}
	keys := make([]SortKey, 0, len(segments))
	seen := make(map[string]struct{}, len(segments))
	for _, segment := range segments {
		desc := strings.HasPrefix(segment, "-")
		if desc || strings.HasPrefix(segment, "+") {
			segment = segment[1:]
		}
		field, ok := resolve(segment)
		if !ok {
			return nil, validation("sort", "invalid_sort")
		}
		if _, duplicate := seen[field]; duplicate {
			return nil, validation("sort", "invalid_sort")
		}
		seen[field] = struct{}{}
		keys = append(keys, SortKey{Field: field, Desc: desc})
	}
	return keys, nil
}

func validSortFieldName(field string) bool {
	if len(field) == 0 {
		return false
	}
	for _, segment := range strings.Split(field, ".") {
		if !validSortFieldSegment(segment) {
			return false
		}
	}
	return true
}

func effectiveSortKeys(requested []SortKey) []SortKey {
	if len(requested) == 0 {
		return []SortKey{{Field: systemFieldCreatedAt}, {Field: systemFieldID}}
	}
	keys := append([]SortKey(nil), requested...)
	if keys[len(keys)-1].Field != systemFieldID && keys[len(keys)-1].Field != internalRowIDSort {
		keys = append(keys, SortKey{Field: systemFieldID, Desc: keys[len(keys)-1].Desc})
	}
	return keys
}

func filterField(collection schema.Collection, name string) (schema.Field, bool) {
	switch name {
	case systemFieldID:
		return schema.Field{Name: systemFieldID, ColumnName: systemFieldID, Type: schema.TypeUUID, Indexed: true}, true
	case internalRowIDSort:
		return schema.Field{Name: systemFieldID, ColumnName: systemFieldID, Type: schema.TypeUUID, Indexed: true}, true
	case systemFieldCreatedAt:
		return schema.Field{Name: name, ColumnName: name, Type: schema.TypeTimestampTZ, Indexed: true}, true
	case systemFieldUpdatedAt:
		return schema.Field{Name: name, ColumnName: name, Type: schema.TypeTimestampTZ}, true
	}
	for _, field := range collection.Fields {
		if field.Name == name {
			return field, true
		}
	}
	return schema.Field{}, false
}
