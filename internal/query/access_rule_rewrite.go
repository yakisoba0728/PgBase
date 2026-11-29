package query

import (
	"encoding/json"
	"strings"
)

const ruleRequestBodyPrefix = "@request.body."

// RewriteAccessRuleSource rewrites the record paths of one stored rule
// expression with the rule grammar's own tokens, so string literals, numbers,
// keywords, macros, function names and request references other than
// @request.body are never touched. rewrite receives and returns each path in
// its persisted AST form (`title:lower`, `author.name`, `@collection.posts.title`,
// `__pgbase_request_body_title`). The result is parsed again and returned as
// its AST JSON, so a caller can check it against the AST it rewrote itself; ok
// is false when the source or its rewrite does not parse.
func RewriteAccessRuleSource(source string, rewrite func(path string) string) (string, json.RawMessage, bool) {
	if _, err := ParseAccessRule(source); err != nil {
		return "", nil, false
	}
	parser := &filterParser{input: source}
	var out strings.Builder
	out.Grow(len(source))
	for parser.pos < len(source) {
		start := parser.pos
		current := source[start]
		switch {
		case current == '\'' || current == '"':
			if _, ok := parser.consumeString(); !ok {
				return "", nil, false
			}
			out.WriteString(source[start:parser.pos])
		case current >= '0' && current <= '9':
			if _, ok := parser.consumeNumber(); !ok {
				return "", nil, false
			}
			out.WriteString(source[start:parser.pos])
		case isWordByte(current) || current == '@':
			word, _ := parser.consumeWord()
			out.WriteString(rewriteRuleSourceWord(word, source[parser.pos:], rewrite))
		default:
			out.WriteByte(current)
			parser.pos++
		}
	}
	rewritten := out.String()
	rule, err := ParseAccessRule(rewritten)
	if err != nil {
		return "", nil, false
	}
	rule.Expression = nil
	raw, err := json.Marshal(rule)
	if err != nil {
		return "", nil, false
	}
	return rewritten, raw, true
}

// rewriteRuleSourceWord maps one word token as parseOperand reads it: only
// record paths, @collection paths and @request.body keys name catalog fields.
func rewriteRuleSourceWord(word, rest string, rewrite func(string) string) string {
	switch word {
	case "true", "false", "null":
		return word
	case "geoDistance", "strftime":
		if strings.HasPrefix(strings.TrimLeft(rest, " \t\r\n"), "(") {
			return word
		}
	}
	if strings.HasPrefix(word, ruleRequestBodyPrefix) {
		key := ruleRequestPrefix + "body_" + strings.TrimPrefix(word, ruleRequestBodyPrefix)
		if replaced, ok := strings.CutPrefix(rewrite(key), ruleRequestPrefix+"body_"); ok {
			return ruleRequestBodyPrefix + replaced
		}
		return word
	}
	if strings.HasPrefix(word, "@") && !strings.HasPrefix(word, "@collection.") {
		return word
	}
	return rewrite(word)
}
