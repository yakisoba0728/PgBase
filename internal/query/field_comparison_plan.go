package query

import (
	"strings"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

func planFieldComparison(root schema.Collection, comparison *plannedRelationComparison) error {
	input := comparison.input
	other, found := filterField(root, input.otherField)
	if !found || other.Type == schema.TypeRelation || strings.Contains(input.otherField, ".") {
		return validation("filter", "unknown_field")
	}
	other, identityCollectionID := textIdentityField(root, other)
	left := comparison.rootField
	if _, err := bindFieldComparison(*left, other, input); err != nil {
		return err
	}
	comparison.otherRootField = &other
	comparison.otherRootIdentityCollectionID = identityCollectionID
	return nil
}

// The derived type and SQL function are bound together so planning and
// rendering cannot disagree about a modifier's result.
type comparisonColumn struct {
	kind     schema.FieldType
	function string
}

func bindComparisonColumn(kind schema.FieldType, modifier string) (comparisonColumn, error) {
	if modifier == "" {
		return comparisonColumn{kind: kind}, nil
	}
	if kind == schema.TypeText || kind == schema.TypeEditor {
		switch modifier {
		case "lower":
			return comparisonColumn{kind: kind, function: "lower"}, nil
		case "length":
			return comparisonColumn{kind: schema.TypeInteger, function: "char_length"}, nil
		}
	}
	return comparisonColumn{}, validation("filter", "unsupported_modifier")
}

func (c comparisonColumn) sql(column string) string {
	if c.function == "" {
		return column
	}
	return c.function + "(" + column + ")"
}

type fieldComparison struct {
	left, right comparisonColumn
}

func bindFieldComparison(left, right schema.Field, comparison filterComparison) (fieldComparison, error) {
	switch comparison.operator {
	case "=", "!=", "<", "<=", ">", ">=", "~", "!~":
	default:
		return fieldComparison{}, validation("filter", "invalid_filter")
	}
	if left.Type != right.Type {
		return fieldComparison{}, validation("filter", "type_mismatch")
	}
	switch left.Type {
	case schema.TypeText, schema.TypeEditor, schema.TypeBoolean, schema.TypeInteger,
		schema.TypeBigInt, schema.TypeNumeric, schema.TypeUUID, schema.TypeTimestampTZ, schema.TypeAutoDate:
	default:
		return fieldComparison{}, validation("filter", "type_mismatch")
	}
	lhs, err := bindComparisonColumn(left.Type, comparison.modifier)
	if err != nil {
		return fieldComparison{}, err
	}
	rhs, err := bindComparisonColumn(right.Type, comparison.otherModifier)
	if err != nil {
		return fieldComparison{}, err
	}
	if lhs.kind != rhs.kind {
		return fieldComparison{}, validation("filter", "type_mismatch")
	}
	if (comparison.operator == "~" || comparison.operator == "!~") && lhs.kind != schema.TypeText && lhs.kind != schema.TypeEditor {
		return fieldComparison{}, validation("filter", "type_mismatch")
	}
	if lhs.kind == schema.TypeBoolean && comparison.operator != "=" && comparison.operator != "!=" {
		return fieldComparison{}, validation("filter", "type_mismatch")
	}
	return fieldComparison{left: lhs, right: rhs}, nil
}
