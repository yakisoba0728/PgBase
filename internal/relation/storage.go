package relation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// replaceMulti replaces every present multi relation in field-ordinal order.
// Omitted patch values are untouched and an explicit empty array clears all
// edges. Positions are the input array's zero-based order. The caller owns the
// transaction and must acquire collection/row locks first.
func (b *Bindings) replaceMulti(ctx context.Context, tx pgx.Tx, sourceID uuid.UUID, input writeInput) error {
	if tx == nil || sourceID == uuid.Nil || !b.accepts(input) {
		return ErrInvalidBinding
	}
	for index, value := range input.relations {
		field := b.fields[index]
		if !value.Present || field.spec.Cardinality != schema.RelationMultiple {
			continue
		}
		if _, err := tx.Exec(ctx, "delete from "+field.storageSQL+" where source_id = $1", sourceID); err != nil {
			return fmt.Errorf("replace relation values: %w", err)
		}
		if len(value.IDs) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, "insert into "+field.storageSQL+` (source_id, target_id, position)
			select $1, target_id, (ordinality - 1)::integer
			from unnest($2::uuid[]) with ordinality as targets(target_id, ordinality)`, sourceID, value.IDs); err != nil {
			return fmt.Errorf("replace relation values: %w", err)
		}
	}
	return nil
}

// RowsQuerier is the minimal read surface Hydrate needs. Both pgx.Tx and the
// repository database pool satisfy it.
type RowsQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// ErrHydrationBudgetExceeded reports that HydrateBounded observed one more
// junction row than the caller's remaining budget. Its text deliberately
// excludes relation values and physical storage identifiers.
var ErrHydrationBudgetExceeded = errors.New("relation hydration budget exceeded")

type trailingRowScanner struct {
	row      pgx.Rows
	trailing []any
}

func (s trailingRowScanner) Scan(destinations ...any) error {
	all := make([]any, 0, len(destinations)+len(s.trailing))
	all = append(all, destinations...)
	all = append(all, s.trailing...)
	return s.row.Scan(all...)
}

// recordColumns renders the base-record projection the record codec decodes.
// Numeric columns are read as text because pgx's binary Numeric decoder drops
// PostgreSQL's display scale for zero, which the lossless numeric string
// contract must preserve.
func recordColumns(alias string, fields []schema.Field) []string {
	columns := []string{
		relationQualified(alias, "id"),
		relationQualified(alias, "created_at"),
		relationQualified(alias, "updated_at"),
	}
	for _, field := range fields {
		if field.Type == schema.TypeFile ||
			(field.Type == schema.TypeRelation && field.Relation != nil && field.Relation.Cardinality == schema.RelationMultiple) {
			continue
		}
		column := relationQualified(alias, field.ColumnName)
		if field.Type == schema.TypeNumeric {
			column += "::text"
		}
		columns = append(columns, column)
	}
	return columns
}

// ReadRecords reads a bounded set of base rows for one collection in a single
// ordered query. The returned map is keyed from a separately scanned ID, so a
// decoder cannot make the record body disagree with its batch identity.
func ReadRecords(
	ctx context.Context,
	querier RowsQuerier,
	collection schema.Collection,
	ids []uuid.UUID,
	decode func(pgx.Row) (map[string]any, error),
) (map[uuid.UUID]map[string]any, error) {
	if querier == nil || decode == nil {
		return nil, ErrInvalidBinding
	}
	unique := uniqueSortedUUIDs(ids)
	if len(unique) != len(ids) {
		return nil, ErrInvalidBinding
	}
	if len(unique) == 0 {
		return nil, nil
	}
	fields := append([]schema.Field(nil), collection.Fields...)
	sort.Slice(fields, func(left, right int) bool {
		if fields[left].Ordinal != fields[right].Ordinal {
			return fields[left].Ordinal < fields[right].Ordinal
		}
		return fields[left].Name < fields[right].Name
	})
	table := pgx.Identifier{"app", collection.TableName}.Sanitize()
	alias := pgx.Identifier{collection.TableName}.Sanitize()
	idColumn := relationQualified(collection.TableName, "id")
	columns := append(recordColumns(collection.TableName, fields), idColumn)
	statement := "select " + strings.Join(columns, ", ") + " from " + table + " as " + alias +
		" where " + idColumn + " = any($1::uuid[]) order by " + idColumn
	rows, err := querier.Query(ctx, statement, unique)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make(map[uuid.UUID]map[string]any, len(unique))
	for rows.Next() {
		var id uuid.UUID
		record, decodeErr := decode(trailingRowScanner{row: rows, trailing: []any{&id}})
		if decodeErr != nil {
			return nil, decodeErr
		}
		if id == uuid.Nil || record == nil || records[id] != nil {
			return nil, ErrInvalidStoredValue
		}
		records[id] = record
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func relationQualified(alias, column string) string {
	return pgx.Identifier{alias}.Sanitize() + "." + pgx.Identifier{column}.Sanitize()
}

// Hydrate fills every multi-relation field in records with []string values.
// All bound junctions are combined into one ordered query, so a wide catalog
// cannot turn one record operation into hundreds of database round trips.
func (b *Bindings) Hydrate(
	ctx context.Context,
	querier RowsQuerier,
	sourceIDs []uuid.UUID,
	records map[uuid.UUID]map[string]any,
) error {
	if b == nil {
		return ErrInvalidBinding
	}
	_, err := b.multiple.hydrate(ctx, querier, sourceIDs, records, -1)
	return err
}

// HydrateBounded fills multi-relation fields while reading at most remaining
// junction rows plus one overflow probe. Used is the number of observed rows,
// including that probe when ErrHydrationBudgetExceeded is returned. Records
// may be partially hydrated on any error and must then be discarded.
func (b *Bindings) HydrateBounded(
	ctx context.Context,
	querier RowsQuerier,
	sourceIDs []uuid.UUID,
	records map[uuid.UUID]map[string]any,
	remaining int,
) (used int, err error) {
	if b == nil || remaining < 0 {
		return 0, ErrInvalidBinding
	}
	return b.multiple.hydrate(ctx, querier, sourceIDs, records, remaining)
}

// HydrateFieldsBounded is the projection-aware read facet. It hydrates only
// the named multi-relation fields, in catalog ordinal order, so a caller's
// field projection cannot spend row or query budgets on hidden junctions.
// Unknown, duplicate, or non-multi field names fail closed before any query.
func (b *Bindings) HydrateFieldsBounded(
	ctx context.Context,
	querier RowsQuerier,
	sourceIDs []uuid.UUID,
	records map[uuid.UUID]map[string]any,
	fieldNames []string,
	remaining int,
) (used int, err error) {
	if remaining < 0 {
		return 0, ErrInvalidBinding
	}
	fields, err := b.selectedMultiFields(fieldNames)
	if err != nil {
		return 0, err
	}
	return fields.hydrate(ctx, querier, sourceIDs, records, remaining)
}

// hydrate uses a negative remaining value only for the legacy unbounded
// Hydrate wrapper. HydrateBounded rejects negative budgets at its interface.
func (fields hydrationFields) hydrate(
	ctx context.Context,
	querier RowsQuerier,
	sourceIDs []uuid.UUID,
	records map[uuid.UUID]map[string]any,
	remaining int,
) (used int, err error) {
	if querier == nil || records == nil {
		return 0, ErrInvalidBinding
	}
	ids := uniqueSortedUUIDs(sourceIDs)
	if len(ids) == 0 {
		return 0, nil
	}
	for _, id := range ids {
		if id == uuid.Nil {
			return 0, ErrInvalidBinding
		}
		if records[id] == nil {
			records[id] = make(map[string]any)
		}
	}
	if len(fields) == 0 {
		return 0, nil
	}
	for _, field := range fields {
		for _, id := range ids {
			records[id][field.field.Name] = []string{}
		}
	}
	statement, arguments := fields.batchQuery(ids, remaining)
	rows, err := querier.Query(ctx, statement, arguments...)
	if err != nil {
		return 0, fmt.Errorf("hydrate relation values: %w", err)
	}
	defer rows.Close()
	invalidStoredValue := false
	for rows.Next() {
		used++
		if remaining >= 0 && used > remaining {
			return used, ErrHydrationBudgetExceeded
		}
		var fieldIndex, position int
		var sourceID, targetID uuid.UUID
		if err := rows.Scan(&fieldIndex, &sourceID, &targetID, &position); err != nil {
			return used, fmt.Errorf("hydrate relation values: %w", err)
		}
		if !fields.appendEdge(records[sourceID], fieldIndex, targetID, position) {
			// LIMIT can return a non-prefix of the ordered edges. A later
			// overflow probe must take precedence over gaps in this sample.
			invalidStoredValue = true
		}
	}
	if err := rows.Err(); err != nil {
		return used, fmt.Errorf("hydrate relation values: %w", err)
	}
	if invalidStoredValue {
		return used, ErrInvalidStoredValue
	}
	for _, id := range ids {
		if !fields.validCardinality(records[id]) {
			return used, ErrInvalidStoredValue
		}
	}
	return used, nil
}

func (fields hydrationFields) batchQuery(ids []uuid.UUID, remaining int) (string, []any) {
	selects := make([]string, len(fields))
	for index, field := range fields {
		selects[index] = "select " + strconv.Itoa(index) + " as field_index, source_id, target_id, position from " +
			field.storageSQL + " where source_id = any($1::uuid[])"
	}
	statement := strings.Join(selects, " union all ")
	arguments := []any{ids}
	if remaining >= 0 && remaining < math.MaxInt {
		// Limit the Append before sorting so PostgreSQL sorts only the bounded probe.
		statement = "select field_index, source_id, target_id, position from (" + statement +
			" limit $2) as bounded_hydration"
		arguments = append(arguments, remaining+1)
	}
	return statement + " order by field_index, source_id, position", arguments
}

// Both readers start each field with an empty slice. Its length is the next
// expected position, so no separate per-source counters are needed.
func (fields hydrationFields) appendEdge(record map[string]any, index int, target uuid.UUID, position int) bool {
	if index < 0 || index >= len(fields) || target == uuid.Nil {
		return false
	}
	name := fields[index].field.Name
	values, ok := record[name].([]string)
	if !ok || position != len(values) {
		return false
	}
	record[name] = append(values, target.String())
	return true
}

func (fields hydrationFields) validCardinality(record map[string]any) bool {
	for _, field := range fields {
		values, ok := record[field.field.Name].([]string)
		if !ok || len(values) < field.spec.MinSelect || len(values) > field.spec.MaxSelect {
			return false
		}
	}
	return true
}

func uniqueSortedUUIDs(values []uuid.UUID) []uuid.UUID {
	unique := make(map[uuid.UUID]struct{}, len(values))
	for _, value := range values {
		unique[value] = struct{}{}
	}
	return sortedMapKeys(unique, sortUUIDs)
}
