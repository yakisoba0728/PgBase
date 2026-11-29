package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/jsonvalue"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	defaultPageLimit = 50
	maximumPageLimit = 200
)

func CompileInsert(collection schema.Collection, input map[string]json.RawMessage, id uuid.UUID) (Statement, error) {
	decoded, err := decodeInput(collection, input)
	if err != nil {
		return Statement{}, err
	}
	fields := fieldsByOrdinal(collection)
	for _, field := range fields {
		if field.Required && field.Type != schema.TypeFile && len(field.Default) == 0 {
			if _, present := decoded[field.Name]; !present {
				if field.Type == schema.TypeRelation {
					return Statement{}, validation(field.Name, "relation_min_select")
				}
				return Statement{}, validation(field.Name, "required")
			}
		}
	}

	columns := []string{quoted("id"), quoted("created_at"), quoted("updated_at")}
	args := []any{id}
	values := []string{"$1", "statement_timestamp()", "statement_timestamp()"}
	for _, field := range fields {
		value, present := decoded[field.Name]
		if !present {
			continue
		}
		if isMultipleRelation(field) {
			continue
		}
		columns = append(columns, quoted(field.ColumnName))
		args = append(args, value)
		values = append(values, fmt.Sprintf("$%d", len(args)))
	}
	return Statement{
		SQL: "INSERT INTO " + quotedTable(collection) + " (" + strings.Join(columns, ", ") + ") VALUES (" +
			strings.Join(values, ", ") + ") RETURNING " + selectedColumns(collection),
		Args: args,
	}, nil
}

func CompileSelectByID(collection schema.Collection, id uuid.UUID) Statement {
	return compileSelectByIDWithMembership(collection, id, nil)
}

func compileSelectByIDWithMembership(collection schema.Collection, id uuid.UUID, membership *int64) Statement {
	statement := Statement{
		SQL:  "SELECT " + selectedColumns(collection) + " FROM " + quotedTable(collection) + " WHERE " + quoted("id") + " = $1",
		Args: []any{id},
	}
	if membership != nil {
		builder := &statementBuilder{args: statement.Args}
		statement.SQL += " AND " + rootMembershipPredicate(collection, collection.TableName, membership, builder)
		statement.Args = builder.args
	}
	return statement
}

// compileSelectByIDWithRevision is CompileSelectByID plus the record's
// revision columns, read by primary-key scalar subqueries in the same
// statement (and so the same snapshot) as the row. The subqueries keep the
// root FROM clause unchanged, so collection fields named like revision
// columns cannot become ambiguous. The two trailing columns are NULL when no
// revision row exists; scan them with revisionTrailingScanner.
func compileSelectByIDWithRevision(collection schema.Collection, id uuid.UUID) Statement {
	const revision = " FROM pgbase_meta.record_revisions pgbase_revision WHERE pgbase_revision.collection_id = $2 AND pgbase_revision.record_id = $1)"
	return Statement{
		SQL: "SELECT " + selectedColumns(collection) +
			", (SELECT pgbase_revision.version" + revision +
			", (SELECT pgbase_revision.validator" + revision +
			" FROM " + quotedTable(collection) + " WHERE " + quoted("id") + " = $1",
		Args: []any{id, collection.ID},
	}
}

// revisionTrailingScanner appends the revision destinations after the record
// destinations chosen by EncodeRecord.
type revisionTrailingScanner struct {
	row       RowScanner
	version   *int64
	validator []byte
}

func (r *revisionTrailingScanner) Scan(destinations ...any) error {
	return r.row.Scan(append(destinations, &r.version, &r.validator)...)
}

func CompileUpdate(collection schema.Collection, id uuid.UUID, input map[string]json.RawMessage) (Statement, error) {
	return compileUpdate(collection, id, input, false)
}

func CompileUpdateWithSidecar(collection schema.Collection, id uuid.UUID, input map[string]json.RawMessage) (Statement, error) {
	return compileUpdate(collection, id, input, true)
}

func compileUpdate(collection schema.Collection, id uuid.UUID, input map[string]json.RawMessage, _ bool) (Statement, error) {
	decoded, err := decodeInput(collection, input)
	if err != nil {
		return Statement{}, err
	}
	assignments := make([]string, 0, len(decoded)+1)
	args := make([]any, 0, len(decoded)+2)
	for _, field := range fieldsByOrdinal(collection) {
		value, present := decoded[field.Name]
		if !present {
			continue
		}
		if isMultipleRelation(field) {
			continue
		}
		args = append(args, value)
		assignments = append(assignments, fmt.Sprintf("%s = $%d", quoted(field.ColumnName), len(args)))
	}
	assignments = append(assignments, quoted("updated_at")+" = statement_timestamp()")
	args = append(args, id)
	return Statement{
		SQL: "UPDATE " + quotedTable(collection) + " SET " + strings.Join(assignments, ", ") +
			fmt.Sprintf(" WHERE %s = $%d RETURNING %s", quoted("id"), len(args), selectedColumns(collection)),
		Args: args,
	}, nil
}

func compileListPageOffset(filter filterNode, order orderSpec, after *pageBoundary, fetchLimit, offset int, ownerID *uuid.UUID, policy ...ruleBinding) (Statement, error) {
	rows, err := compileListRows(filter, order, after, ownerID, policy...)
	if err != nil {
		return Statement{}, err
	}
	builder := &statementBuilder{args: rows.Args}
	statement := "SELECT " + selectedColumns(order.root) + rows.SQL + order.orderBy() + " LIMIT " + builder.placeholder(fetchLimit)
	if offset > 0 {
		statement += " OFFSET " + builder.placeholder(offset)
	}
	return Statement{SQL: statement, Args: builder.args}, nil
}

func compileListRows(filter filterNode, order orderSpec, after *pageBoundary, ownerID *uuid.UUID, policy ...ruleBinding) (Statement, error) {
	builder := &statementBuilder{}
	filterSQL, err := compileFilter(order.root, filter, builder)
	if err != nil {
		return Statement{}, err
	}
	var conditions []string
	if filterSQL != "" {
		conditions = append(conditions, filterSQL)
	}
	if membership := after.membershipBoundary(); membership != nil {
		conditions = append(conditions, rootMembershipPredicate(order.root, order.root.TableName, membership, builder))
	}
	if after != nil && !after.membershipOnly {
		keysetSQL, err := order.keyset(after, builder)
		if err != nil {
			return Statement{}, err
		}
		conditions = append(conditions, keysetSQL)
	}
	if ownerID != nil {
		conditions = append(conditions, `EXISTS (SELECT 1 FROM pgbase_meta.record_owners AS "rq_owner" WHERE "rq_owner".collection_id = `+builder.placeholder(order.root.AccessCollectionID())+` AND "rq_owner".record_id = `+quoted(order.root.TableName)+`.`+quoted("id")+` AND "rq_owner".user_id = `+builder.placeholder(*ownerID)+`)`)
	}
	if len(policy) > 0 && policy[0].rule != nil {
		predicate, args, err := compilePolicyPredicateWithRequest(*policy[0].rule, order.root, policy[0].collection, order.root.TableName, policy[0].principal, len(builder.args), policy[0].catalog, policy[0].request)
		if err != nil {
			return Statement{}, err
		}
		conditions = append(conditions, "("+predicate+")")
		builder.args = append(builder.args, args...)
	}
	statement := " FROM " + quotedTable(order.root)
	if len(conditions) > 0 {
		statement += " WHERE " + strings.Join(conditions, " AND ")
	}
	return Statement{SQL: statement, Args: builder.args}, nil
}

func rootMembershipPredicate(collection schema.Collection, rootAlias string, membership *int64, builder *statementBuilder) string {
	return "EXISTS (SELECT 1 FROM pgbase_meta.record_creation_ordinals AS " + quoted("rq_membership") +
		" WHERE " + qualified("rq_membership", "collection_id") + " = " + builder.placeholder(collection.AccessCollectionID()) +
		" AND " + qualified("rq_membership", "record_id") + " = " + qualified(rootAlias, systemFieldID) +
		" AND " + qualified("rq_membership", "ordinal") + " <= " + builder.placeholder(*membership) + ")"
}

type ruleBinding struct {
	rule       *accessrule.Rule
	principal  identity.Subject
	collection schema.Collection
	catalog    schema.Catalog
	request    *accessrule.RequestContext
}

func compilePolicyPredicateWithRequest(rule accessrule.Rule, visible, policy schema.Collection, alias string, principal identity.Subject, offset int, catalog schema.Catalog, request *accessrule.RequestContext) (string, []any, error) {
	compile := func(target schema.Collection, targetAlias string) (string, []any, error) {
		return accessrule.CompilePolicy(rule, accessrule.PolicyContext{
			Catalog: catalog, Collection: target, Alias: targetAlias, Principal: principal,
			Request: request, ArgOffset: offset,
		})
	}
	if !visible.IsView() || visible.IsSQLView() {
		return compile(policyCollection(visible), alias)
	}
	if policy.ID == uuid.Nil {
		return "", nil, schema.ErrConflict
	}
	policyAlias := alias + "_policy"
	predicate, args, err := compile(policy, policyAlias)
	if err != nil {
		return "", nil, err
	}
	return "EXISTS (SELECT 1 FROM " + quotedTable(policy) + " AS " + quoted(policyAlias) + " WHERE " + qualified(policyAlias, systemFieldID) + "=" + qualified(alias, systemFieldID) + " AND (" + predicate + "))", args, nil
}

type statementBuilder struct {
	args []any
}

func (b *statementBuilder) placeholder(value any) string {
	b.args = append(b.args, value)
	return fmt.Sprintf("$%d", len(b.args))
}

func rootOrderTerm(key SortKey, field schema.Field, allowViewScan ...bool) (orderTerm, error) {
	if field.Type == schema.TypeJSONB || field.Type == schema.TypeGeoPoint || field.Type == schema.TypeFile || field.Type == schema.TypePassword {
		return orderTerm{}, validation("sort", "unsupported_type")
	}
	indexHint, indexed := indexedOrderHint(field, orderIndexRoot)
	if !indexed && (len(allowViewScan) == 0 || !allowViewScan[0]) {
		return orderTerm{}, validation("sort", "unindexed_field")
	}
	sqlView := len(allowViewScan) != 0 && allowViewScan[0]
	term := orderTerm{
		key: key, expression: quoted(field.ColumnName), cursorField: field, indexHint: indexHint,
		// A SQL view column carries no NOT NULL guarantee whatever the field
		// declares, so only table-backed columns may skip NULL handling.
		notNull: notNullColumn(field) && !sqlView,
	}
	if key.Desc && notNullColumn(field) {
		term.nulls = orderNullsFirst
	}
	return term, nil
}

func notNullColumn(field schema.Field) bool {
	switch field.Name {
	case systemFieldID, systemFieldCreatedAt:
		return true
	}
	return field.Required
}

func compileFilter(collection schema.Collection, node filterNode, builder *statementBuilder) (string, error) {
	if node == nil {
		return "", nil
	}
	switch compiled := node.(type) {
	case filterAnd:
		return compileFilterGroup(collection, compiled.children, " AND ", builder)
	case filterOr:
		return compileFilterGroup(collection, compiled.children, " OR ", builder)
	case filterComparison:
		return compileComparison(collection, compiled, builder)
	default:
		return "", validation("filter", "invalid_filter")
	}
}

func compileFilterGroup(collection schema.Collection, children []filterNode, separator string, builder *statementBuilder) (string, error) {
	parts := make([]string, 0, len(children))
	for _, child := range children {
		part, err := compileFilter(collection, child, builder)
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
	}
	return "(" + strings.Join(parts, separator) + ")", nil
}

func compileComparison(collection schema.Collection, comparison filterComparison, builder *statementBuilder) (string, error) {
	if comparison.function != nil {
		column, field, err := compileFilterFunction(collection, comparison.function, builder)
		if err != nil {
			return "", err
		}
		return compileQualifiedComparison(field, comparison, column, builder)
	}
	field, ok := filterField(collection, comparison.field)
	if !ok {
		segments := strings.Split(comparison.field, ".")
		if len(segments) > 1 {
			if root, found := filterField(collection, segments[0]); found && root.Type == schema.TypeJSONB {
				column, dynamic := jsonPathExpression(quoted(root.ColumnName), segments[1:], comparison.value)
				return compileQualifiedComparison(dynamic, comparison, column, builder)
			}
		}
	}
	field, identityCollectionID := textIdentityField(collection, field)
	column := quoted(field.ColumnName)
	if identityCollectionID != uuid.Nil {
		if identityEqualityLookup(comparison) {
			return compileIdentityEquality(identityCollectionID, qualified(collection.TableName, systemFieldID), comparison, builder), nil
		}
		column = recordIdentityExpression(identityCollectionID, qualified(collection.TableName, systemFieldID))
	}
	if !ok {
		return "", validation("filter", "unknown_field")
	}
	if field.Type == schema.TypeJSONB || field.Type == schema.TypeGeoPoint || field.Type == schema.TypeFile || field.Type == schema.TypePassword {
		return "", validation("filter", "unsupported_type")
	}
	if isMultipleRelation(field) {
		return "", validation("filter", "relation_filter_unsupported")
	}
	if comparison.otherField != "" {
		other, ok := filterField(collection, comparison.otherField)
		if !ok {
			return "", validation("filter", "unknown_field")
		}
		other, otherIdentityCollectionID := textIdentityField(collection, other)
		otherColumn := quoted(other.ColumnName)
		if otherIdentityCollectionID != uuid.Nil {
			otherColumn = recordIdentityExpression(otherIdentityCollectionID, qualified(collection.TableName, systemFieldID))
		}
		return compileFieldComparison(field, other, comparison, column, otherColumn)
	}
	return compileQualifiedComparison(field, comparison, column, builder)
}

func compileFilterFunction(collection schema.Collection, fn *filterFunction, builder *statementBuilder, aliases ...string) (string, schema.Field, error) {
	column := func(name string) string {
		if len(aliases) != 0 {
			return qualified(aliases[0], name)
		}
		return quoted(name)
	}
	resolveNumeric := func(arg filterOperand) (string, error) {
		if arg.field != "" {
			field, ok := filterField(collection, arg.field)
			if !ok {
				return "", validation("filter", "unknown_field")
			}
			if field.Type == schema.TypeGeoPoint && (strings.HasSuffix(arg.field, ".lon") || strings.HasSuffix(arg.field, ".lat")) {
				return "", validation("filter", "invalid_filter")
			}
			if field.Type != schema.TypeInteger && field.Type != schema.TypeBigInt && field.Type != schema.TypeNumeric {
				return "", validation("filter", "type_mismatch")
			}
			return column(field.ColumnName), nil
		}
		if arg.literal.kind != filterLiteralNumber {
			return "", validation("filter", "type_mismatch")
		}
		value, err := decodeFilterValue(schema.Field{Type: schema.TypeNumeric}, arg.literal)
		if err != nil {
			return "", err
		}
		return builder.placeholder(value), nil
	}
	if fn.name == "geoDistance" {
		if len(fn.args) != 4 {
			return "", schema.Field{}, validation("filter", "invalid_filter")
		}
		values := make([]string, 4)
		for i, arg := range fn.args {
			if arg.field != "" && strings.Contains(arg.field, ".") {
				parts := strings.Split(arg.field, ".")
				field, ok := filterField(collection, parts[0])
				if ok && field.Type == schema.TypeGeoPoint && len(parts) == 2 && (parts[1] == "lon" || parts[1] == "lat") {
					values[i] = geoPointExpression(column(field.ColumnName), parts[1])
					continue
				}
			}
			var err error
			values[i], err = resolveNumeric(arg)
			if err != nil {
				return "", schema.Field{}, err
			}
		}
		expr := "(6371 * acos(LEAST(1, GREATEST(-1, cos(radians(" + values[1] + "))*cos(radians(" + values[3] + "))*cos(radians(" + values[2] + ")-radians(" + values[0] + "))+sin(radians(" + values[1] + "))*sin(radians(" + values[3] + "))))))"
		return expr, schema.Field{Type: schema.TypeNumeric}, nil
	}
	if fn.name == "strftime" {
		if len(fn.args) < 1 || len(fn.args) > 10 || fn.args[0].literal.kind != filterLiteralString {
			return "", schema.Field{}, validation("filter", "invalid_filter")
		}
		format := strings.NewReplacer("%Y", "YYYY", "%m", "MM", "%d", "DD", "%H", "HH24", "%M", "MI", "%S", "SS", "%w", "D").Replace(fn.args[0].literal.text)
		value := "clock_timestamp()"
		if len(fn.args) > 1 {
			arg := fn.args[1]
			if arg.field != "" {
				field, ok := filterField(collection, arg.field)
				if !ok {
					return "", schema.Field{}, validation("filter", "unknown_field")
				}
				if field.Type != schema.TypeTimestampTZ && field.Type != schema.TypeAutoDate {
					return "", schema.Field{}, validation("filter", "type_mismatch")
				}
				value = column(field.ColumnName)
			} else if arg.literal.kind == filterLiteralString {
				value = builder.placeholder(arg.literal.text) + "::timestamptz"
			} else {
				return "", schema.Field{}, validation("filter", "type_mismatch")
			}
		}
		if len(fn.args) > 2 {
			return "", schema.Field{}, validation("filter", "unsupported_modifier")
		}
		return "to_char(" + value + "," + builder.placeholder(format) + ")", schema.Field{Type: schema.TypeText}, nil
	}
	return "", schema.Field{}, validation("filter", "invalid_filter")
}

func decodeFilterValue(field schema.Field, literal filterLiteral) (any, error) {
	mismatch := func() (any, error) { return nil, validation("filter", "type_mismatch") }
	text := literal.text
	switch field.Type {
	case schema.TypeBoolean:
		if literal.kind != filterLiteralBool {
			return mismatch()
		}
		return literal.bool, nil
	case schema.TypeInteger:
		if literal.kind != filterLiteralNumber {
			return mismatch()
		}
		value, err := strconv.ParseInt(text, 10, 32)
		if err != nil {
			return mismatch()
		}
		return int32(value), nil
	case schema.TypeBigInt:
		if literal.kind == filterLiteralNumber {
			text = literal.text
		} else if literal.kind == filterLiteralString {
			// keep text
		} else {
			return mismatch()
		}
		if !integerStringInput.MatchString(text) {
			return mismatch()
		}
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return mismatch()
		}
		return value, nil
	case schema.TypeNumeric:
		if literal.kind == filterLiteralString {
			// keep text
		} else if literal.kind != filterLiteralNumber {
			return mismatch()
		}
		if !decimalInput.MatchString(text) || !jsonvalue.ValidPostgresNumber(text) {
			return mismatch()
		}
		var numeric pgtype.Numeric
		if err := numeric.Scan(text); err != nil || !numeric.Valid || numeric.NaN || numeric.InfinityModifier != pgtype.Finite {
			return mismatch()
		}
		return numeric, nil
	case schema.TypeText, schema.TypeEditor:
		if literal.kind != filterLiteralString {
			return mismatch()
		}
		return text, nil
	case schema.TypeTimestampTZ, schema.TypeAutoDate:
		if literal.kind != filterLiteralString {
			return mismatch()
		}
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil || !hasRFC3339Offset(text) {
			return mismatch()
		}
		return parsed.UTC(), nil
	case schema.TypeUUID:
		if literal.kind != filterLiteralString {
			return mismatch()
		}
		parsed, err := uuid.Parse(text)
		if err != nil {
			return mismatch()
		}
		return parsed, nil
	case schema.TypeRelation:
		if field.Relation == nil || field.Relation.Cardinality != schema.RelationSingle || literal.kind != filterLiteralString {
			return mismatch()
		}
		parsed, err := uuid.Parse(text)
		if err != nil || parsed == uuid.Nil {
			return mismatch()
		}
		return parsed, nil
	default:
		return mismatch()
	}
}

func decodeCursorValue(field schema.Field, raw json.RawMessage) (any, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	value, err := decodeFieldValue(field, raw)
	if err != nil {
		return nil, invalidCursor()
	}
	return value, nil
}

func normalizedFetchLimit(limit int) int {
	if limit <= 0 {
		limit = defaultPageLimit
	} else if limit > maximumPageLimit {
		limit = maximumPageLimit
	}
	return limit + 1
}

func selectedColumns(collection schema.Collection) string {
	columns := []string{quoted("id"), quoted("created_at"), quoted("updated_at")}
	for _, field := range fieldsByOrdinal(collection) {
		if field.Type == schema.TypeFile || isMultipleRelation(field) {
			continue
		}
		column := quoted(field.ColumnName)
		if field.Type == schema.TypeNumeric {
			// pgx's binary Numeric decoder drops PostgreSQL's display scale for
			// zero. Text preserves the exact database representation promised by
			// the API's lossless numeric string contract.
			column += "::text"
		}
		columns = append(columns, column)
	}
	return strings.Join(columns, ", ")
}

func quotedTable(collection schema.Collection) string {
	return pgx.Identifier{"app", collection.TableName}.Sanitize()
}

func quoted(name string) string {
	return pgx.Identifier{name}.Sanitize()
}
