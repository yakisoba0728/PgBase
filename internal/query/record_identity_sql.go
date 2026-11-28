package query

import (
	"strings"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	internalRowIDSort = "@rowid"
	externalIDSort    = "@external_id"
)

func textIdentityField(collection schema.Collection, field schema.Field) (schema.Field, uuid.UUID) {
	if field.Name != systemFieldID || collection.RecordID.Kind != schema.RecordIDText {
		return field, uuid.Nil
	}
	field.Type = schema.TypeText
	return field, collection.AccessCollectionID()
}

func externalIdentityCursorField(collection schema.Collection) schema.Field {
	return schema.Field{
		ID:   uuid.NewSHA1(collection.AccessCollectionID(), []byte("external-record-id")),
		Name: "external_record_id", ColumnName: systemFieldID, Type: schema.TypeText, Indexed: true,
	}
}

func recordIdentityExpression(collectionID uuid.UUID, recordIDExpression string) string {
	return `(SELECT "rq_identity"."external_id" FROM "pgbase_meta"."record_identities" AS "rq_identity" WHERE "rq_identity"."collection_kind"='base' AND "rq_identity"."collection_id"='` + collectionID.String() + `'::uuid AND "rq_identity"."internal_id"=` + recordIDExpression + `)`
}

// recordIdentityLookup resolves one external id to its internal record id
// through the UNIQUE (scope_id, external_id) index. A base collection is its
// own identity scope, so the literal is resolved once per statement instead
// of the row's external id being looked up once per candidate row.
func recordIdentityLookup(collectionID uuid.UUID, externalIDPlaceholder string) string {
	id := "'" + collectionID.String() + "'::uuid"
	return `(SELECT "rq_identity_key"."internal_id" FROM "pgbase_meta"."record_identities" AS "rq_identity_key" WHERE "rq_identity_key"."scope_id"=` + id +
		` AND "rq_identity_key"."external_id"=` + externalIDPlaceholder +
		` AND "rq_identity_key"."collection_kind"='base' AND "rq_identity_key"."collection_id"=` + id + `)`
}

// identityEqualityLookup reports whether a text-identity comparison is an
// equality with a string literal, which matches exactly the rows whose
// internal id is the literal's resolved internal id. Every other shape keeps
// comparing the row's external id.
func identityEqualityLookup(comparison filterComparison) bool {
	return comparison.function == nil && comparison.otherField == "" && comparison.modifier == "" &&
		strings.TrimPrefix(comparison.operator, "?") == "=" && comparison.value.kind == filterLiteralString
}

// compileIdentityEquality renders `id = "external"` as an equality on the
// internal id column, so the primary key (or a relation column's index)
// serves it.
func compileIdentityEquality(collectionID uuid.UUID, internalIDColumn string, comparison filterComparison, builder *statementBuilder) string {
	return "(" + internalIDColumn + " = " + recordIdentityLookup(collectionID, builder.placeholder(comparison.value.text)) + ")"
}

func pocketBaseSortKeys(collection schema.Collection, requested []SortKey) []SortKey {
	if collection.RecordID.Kind != schema.RecordIDText {
		return requested
	}
	keys := append([]SortKey(nil), requested...)
	for i := range keys {
		if keys[i].Field == systemFieldID {
			keys[i].Field = externalIDSort
		}
	}
	return keys
}
