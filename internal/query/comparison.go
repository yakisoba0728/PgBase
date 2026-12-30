package query

import (
	"strings"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

func compileQualifiedComparison(field schema.Field, comparison filterComparison, column string, builder *statementBuilder) (string, error) {
	// For scalar operands an any-match operator has the normal meaning.
	comparison.operator = strings.TrimPrefix(comparison.operator, "?")
	switch field.Type {
	case schema.TypeJSONB, schema.TypeGeoPoint, schema.TypeFile, schema.TypePassword:
		return "", relationFilterUnsupported()
	}
	contains := comparison.operator == "~" || comparison.operator == "!~"
	if contains && ((field.Type != schema.TypeText && field.Type != schema.TypeEditor) || comparison.value.kind != filterLiteralString) {
		return "", validation("filter", "type_mismatch")
	}
	if field.Type == schema.TypeBoolean && comparison.operator != "=" && comparison.operator != "!=" {
		return "", validation("filter", "type_mismatch")
	}
	operand, err := bindComparisonColumn(field.Type, comparison.modifier)
	if err != nil {
		return "", err
	}
	column = operand.sql(column)
	if comparison.value.kind == filterLiteralNull {
		switch comparison.operator {
		case "=":
			return "(" + column + " IS NULL)", nil
		case "!=":
			return "(" + column + " IS NOT NULL)", nil
		default:
			return "", validation("filter", "type_mismatch")
		}
	}
	field.Type = operand.kind
	value, err := decodeFilterValue(field, comparison.value)
	if err != nil {
		return "", err
	}
	if field.Type == schema.TypeBoolean && comparison.operator == "!=" {
		value = !value.(bool)
		return "(" + column + " = " + builder.placeholder(value) + ")", nil
	}
	if contains {
		return compileLiteralContains(column, comparison, builder), nil
	}
	return "(" + column + " " + comparison.operator + " " + builder.placeholder(value) + ")", nil
}

var escapeContainsPattern = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Bind the final argument once. Native substring matches use an escaped LIKE
// pattern so a trigram index can serve them. PocketBase only interprets a
// supplied pattern when it contains a percent sign.
func compileLiteralContains(column string, comparison filterComparison, builder *statementBuilder) string {
	pattern := comparison.value.text
	if comparison.literalLeft {
		expr := "strpos(" + builder.placeholder(pattern) + ", " + column + ") > 0"
		if comparison.operator == "!~" {
			expr = "NOT (" + expr + ")"
		}
		return "(" + expr + ")"
	}
	if !comparison.percentWildcard || !strings.Contains(pattern, "%") {
		pattern = "%" + escapeContainsPattern.Replace(pattern) + "%"
	}
	op := "LIKE"
	if comparison.operator == "!~" {
		op = "NOT LIKE"
	}
	return "(" + column + " " + op + " " + builder.placeholder(pattern) + ` ESCAPE '\')`
}

func compileFieldComparison(left, right schema.Field, comparison filterComparison, leftColumn, rightColumn string) (string, error) {
	bound, err := bindFieldComparison(left, right, comparison)
	if err != nil {
		return "", err
	}
	leftColumn = bound.left.sql(leftColumn)
	rightColumn = bound.right.sql(rightColumn)
	if comparison.operator == "~" || comparison.operator == "!~" {
		contains := "(strpos(" + leftColumn + ", " + rightColumn + ") > 0)"
		if comparison.percentWildcard {
			// PocketBase compatibility keeps PocketBase's own field contains:
			// the other field's value is a LIKE pattern, so its '%' and '_'
			// stay wildcards.
			contains = "(" + leftColumn + " LIKE ('%' || " + rightColumn + " || '%') ESCAPE '\\')"
		}
		if comparison.operator == "!~" {
			return "(NOT " + contains + ")", nil
		}
		return contains, nil
	}
	return "(" + leftColumn + " " + comparison.operator + " " + rightColumn + ")", nil
}
