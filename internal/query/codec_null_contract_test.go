package query

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/schematypes"
)

// TestGeneratedCreateTypesAcceptNullExactlyWhereTheCodecDoes keeps the
// generated TypeScript create inputs (internal/schematypes) honest: a
// non-required field's create type includes `| null` only when
// decodeFieldValueMode accepts JSON null for it, so typed SDK code that
// compiles is not rejected with 422.
func TestGeneratedCreateTypesAcceptNullExactlyWhereTheCodecDoes(t *testing.T) {
	t.Parallel()

	one := 1
	selection := []string{"a", "b"}
	type fieldCase struct {
		input schema.FieldInput
		field schema.Field
	}
	plain := func(name string, kind schema.FieldType) fieldCase {
		return fieldCase{
			input: schema.FieldInput{Name: name, Type: kind},
			field: schema.Field{Name: name, Type: kind},
		}
	}
	selectOf := func(name string, kind schema.FieldType) fieldCase {
		c := plain(name, kind)
		c.input.Options = &schema.FieldOptions{AllowedValues: selection}
		c.field.Options = schema.FieldOptions{AllowedValues: selection}
		return c
	}
	relation := func(name string, cardinality schema.RelationCardinality, minSelect int) fieldCase {
		c := plain(name, schema.TypeRelation)
		c.input.Relation = &schema.RelationInput{TargetCollection: "c", Cardinality: cardinality}
		if minSelect > 0 {
			c.input.Relation.MinSelect = &minSelect
		}
		c.field.Relation = &schema.RelationSpec{TargetCollectionID: uuid.New(), Cardinality: cardinality, MinSelect: minSelect, MaxSelect: 5}
		return c
	}
	cases := []fieldCase{
		plain("f_boolean", schema.TypeBoolean),
		plain("f_integer", schema.TypeInteger),
		plain("f_bigint", schema.TypeBigInt),
		plain("f_numeric", schema.TypeNumeric),
		plain("f_text", schema.TypeText),
		selectOf("f_select", schema.TypeText),
		plain("f_editor", schema.TypeEditor),
		plain("f_password", schema.TypePassword),
		plain("f_uuid", schema.TypeUUID),
		plain("f_timestamptz", schema.TypeTimestampTZ),
		selectOf("f_multi", schema.TypeJSONB),
		plain("f_geo", schema.TypeGeoPoint),
		relation("f_single", schema.RelationSingle, 0),
		relation("f_single_min", schema.RelationSingle, one),
		relation("f_multiple", schema.RelationMultiple, 0),
	}

	document := schema.SchemaDocument{Format: schema.SchemaDocumentFormat, Collections: []schema.SchemaDocumentCollection{{Name: "c"}}}
	for _, c := range cases {
		document.Collections[0].Fields = append(document.Collections[0].Fields, c.input)
	}
	output, err := schematypes.Generate(document, schematypes.TypeScript)
	if err != nil {
		t.Fatal(err)
	}
	text := string(output)
	create := text[strings.Index(text, "export type CCreate = {"):]
	create = create[:strings.Index(create, "};")]

	for _, c := range cases {
		line := regexp.MustCompile(`(?m)^  ` + c.input.Name + `\?: (.*);$`).FindStringSubmatch(create)
		if line == nil {
			t.Errorf("%s: missing or required in the generated create input:\n%s", c.input.Name, create)
			continue
		}
		typed := strings.HasSuffix(line[1], " | null")
		_, decodeErr := decodeFieldValueMode(c.field, json.RawMessage(`null`), schema.ValidationModePostgres)
		if accepted := decodeErr == nil; accepted != typed {
			t.Errorf("%s: codec accepts null = %v (err %v), generated type %q", c.input.Name, accepted, decodeErr, line[1])
		}
	}
}
