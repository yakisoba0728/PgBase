package relation

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ReplayHydratedSequential re-reads a bounded ordered set of base records and
// all of their multi relations in one query. It visits complete records in the
// caller's source order and retains only the record currently being visited.
// The decoder must consume the source collection's ordinary record projection
// and return the canonical ID encoded in that record.
func (b *Bindings) ReplayHydratedSequential(
	ctx context.Context,
	querier RowsQuerier,
	sourceIDs []uuid.UUID,
	decode func(pgx.Row) (uuid.UUID, map[string]any, error),
	visit func(uuid.UUID, map[string]any) bool,
) (visited int, err error) {
	if b == nil || querier == nil || decode == nil || visit == nil {
		return 0, ErrInvalidBinding
	}
	if len(sourceIDs) == 0 {
		return 0, nil
	}
	seen := make(map[uuid.UUID]struct{}, len(sourceIDs))
	for _, id := range sourceIDs {
		if id == uuid.Nil {
			return 0, ErrInvalidBinding
		}
		if _, duplicate := seen[id]; duplicate {
			return 0, ErrInvalidBinding
		}
		seen[id] = struct{}{}
	}
	if !b.HasMultiple() {
		return 0, ErrInvalidBinding
	}

	rows, err := querier.Query(ctx, b.replayHydrationStatement(), sourceIDs)
	if err != nil {
		return 0, fmt.Errorf("hydrate relation values: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var metadata replayMetadata
		recordID, record, decodeErr := decode(metadata.scanner(rows))
		if decodeErr != nil {
			return visited, fmt.Errorf("hydrate relation values: %w", decodeErr)
		}
		if visited >= len(sourceIDs) || metadata.sourceOrdinal != int64(visited+1) ||
			metadata.requestedID != sourceIDs[visited] || recordID != metadata.requestedID || record == nil {
			return visited, ErrInvalidStoredValue
		}
		if !metadata.hydrate(b.multiple, record) {
			return visited, ErrInvalidStoredValue
		}
		visited++
		if !visit(recordID, record) {
			rows.Close()
			return visited, rows.Err()
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return visited, fmt.Errorf("hydrate relation values: %w", rowsErr)
	}
	if visited != len(sourceIDs) {
		return visited, ErrInvalidStoredValue
	}
	return visited, nil
}

// The base record is decoded by the caller. These five trailing columns
// belong to the replay query and must be consumed by the same Scan.
type replayMetadata struct {
	requestedID   uuid.UUID
	sourceOrdinal int64
	fieldOrdinals []pgtype.Int4
	targetIDs     []pgtype.UUID
	positions     []pgtype.Int4
}

func (m *replayMetadata) scanner(rows pgx.Rows) pgx.Row {
	return trailingRowScanner{row: rows, trailing: []any{
		&m.requestedID, &m.sourceOrdinal, &m.fieldOrdinals, &m.targetIDs, &m.positions,
	}}
}

func (m *replayMetadata) hydrate(fields hydrationFields, record map[string]any) bool {
	if len(m.fieldOrdinals) != len(m.targetIDs) || len(m.targetIDs) != len(m.positions) {
		return false
	}
	// Replay requires the base codec's empty placeholders. Unlike a batch
	// read, it must never overwrite or extend a pre-populated relation.
	for _, field := range fields {
		values, ok := record[field.field.Name].([]string)
		if !ok || len(values) != 0 {
			return false
		}
	}
	for index, ordinal := range m.fieldOrdinals {
		target, position := m.targetIDs[index], m.positions[index]
		if !ordinal.Valid || !target.Valid || !position.Valid ||
			(index > 0 && m.fieldOrdinals[index-1].Int32 > ordinal.Int32) {
			return false
		}
		if !fields.appendEdge(record, int(ordinal.Int32), uuid.UUID(target.Bytes), int(position.Int32)) {
			return false
		}
	}
	return fields.validCardinality(record)
}

func (b *Bindings) replayHydrationStatement() string {
	const rootAlias = "replay_root"
	var statement strings.Builder
	statement.WriteString(`with requested(source_id, source_ordinal) as (
		select source_id, source_ordinal
		from unnest($1::uuid[]) with ordinality as input(source_id, source_ordinal)
	), hydration_edges as (`)
	for index, field := range b.multiple {
		if index > 0 {
			statement.WriteString("\n\t\tunion all")
		}
		statement.WriteString(`
		select edges.source_id, `)
		statement.WriteString(strconv.Itoa(index))
		statement.WriteString(`::integer as field_ordinal, edges.target_id, edges.position
		from `)
		statement.WriteString(field.storageSQL)
		statement.WriteString(` as edges
		join requested on requested.source_id = edges.source_id`)
	}
	statement.WriteString(`
	), hydrated as (
		select source_id,
			array_agg(field_ordinal order by field_ordinal, position, target_id) as field_ordinals,
			array_agg(target_id order by field_ordinal, position, target_id) as target_ids,
			array_agg(position order by field_ordinal, position, target_id) as positions
		from hydration_edges
		group by source_id
	)
	select `)
	statement.WriteString(strings.Join(b.replayRootColumns(rootAlias), ", "))
	statement.WriteString(`, requested.source_id, requested.source_ordinal,
		coalesce(hydrated.field_ordinals, '{}'::integer[]),
		coalesce(hydrated.target_ids, '{}'::uuid[]),
		coalesce(hydrated.positions, '{}'::integer[])
	from requested
	left join `)
	statement.WriteString(b.source.tableSQL)
	statement.WriteString(` as `)
	statement.WriteString(pgx.Identifier{rootAlias}.Sanitize())
	statement.WriteString(` on `)
	statement.WriteString(relationQualified(rootAlias, "id"))
	statement.WriteString(` = requested.source_id
	left join hydrated on hydrated.source_id = requested.source_id
	order by requested.source_ordinal`)
	return statement.String()
}

func (b *Bindings) replayRootColumns(alias string) []string {
	return recordColumns(alias, b.sourceFields)
}
