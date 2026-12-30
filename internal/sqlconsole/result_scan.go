package sqlconsole

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// scanStatementRows owns rows. All statements in a request share the same
// counters, including the encoded bytes of each successfully accepted row.
func scanStatementRows(rows pgx.Rows, types *pgtype.Map, kind StatementKind, total *Result) (StatementResult, error) {
	defer rows.Close()
	columns, kinds, err := resultColumns(rows.FieldDescriptions(), types)
	if err != nil {
		return StatementResult{}, err
	}
	result := StatementResult{Columns: columns}
	for rows.Next() {
		if total.Rows >= MaximumResultRows {
			return StatementResult{}, fmt.Errorf("%w: rows", ErrResultLimit)
		}
		row, err := decodeResultRow(kinds, rows.RawValues())
		if err != nil {
			return StatementResult{}, err
		}
		encoded, err := EncodeCells(row)
		if err != nil {
			return StatementResult{}, err
		}
		if len(encoded) > MaximumResultBytes-total.Bytes {
			return StatementResult{}, fmt.Errorf("%w: bytes", ErrResultLimit)
		}
		total.Bytes += len(encoded)
		total.Rows++
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return StatementResult{}, err
	}

	tag := rows.CommandTag()
	result.Command = tag.String()
	switch kind {
	case StatementInsert, StatementUpdate, StatementDelete:
		result.AffectedRows = tag.RowsAffected()
		if result.AffectedRows > 0 {
			if total.AffectedRows > MaximumAffectedRows-result.AffectedRows {
				return StatementResult{}, ErrAffectedLimit
			}
			total.AffectedRows += result.AffectedRows
		}
	}
	return result, nil
}

// Resolve types once, even for an empty result. Position is the only unique
// column identity because a statement can return duplicate column names.
func resultColumns(fields []pgconn.FieldDescription, types *pgtype.Map) ([]Column, []CellKind, error) {
	if len(fields) > MaximumResultColumns {
		return nil, nil, fmt.Errorf("%w: columns", ErrResultLimit)
	}
	columns := make([]Column, len(fields))
	kinds := make([]CellKind, len(fields))
	for index, field := range fields {
		dataType, ok := types.TypeForOID(field.DataTypeOID)
		if !ok {
			return nil, nil, fmt.Errorf("unsupported PostgreSQL result type OID %d", field.DataTypeOID)
		}
		columns[index] = Column{Name: field.Name, TypeOID: field.DataTypeOID, TypeName: dataType.Name}
		kinds[index] = resultCellKind(field.DataTypeOID)
	}
	return columns, kinds, nil
}

func resultCellKind(oid uint32) CellKind {
	switch oid {
	case pgtype.BoolOID:
		return CellBoolean
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID:
		return CellInteger
	case pgtype.NumericOID, pgtype.Float4OID, pgtype.Float8OID:
		return CellDecimal
	case pgtype.JSONOID, pgtype.JSONBOID:
		return CellJSON
	case pgtype.ByteaOID:
		return CellBytes
	case pgtype.DateOID, pgtype.TimeOID, pgtype.TimetzOID, pgtype.TimestampOID, pgtype.TimestamptzOID, pgtype.IntervalOID:
		return CellTemporal
	default:
		return CellString
	}
}

func decodeResultRow(kinds []CellKind, rawValues [][]byte) ([]Cell, error) {
	if len(rawValues) != len(kinds) {
		return nil, errors.New("PostgreSQL result row does not match column count")
	}
	row := make([]Cell, len(kinds))
	for index, raw := range rawValues {
		cell, err := resultCell(kinds[index], raw)
		if err != nil {
			return nil, err
		}
		row[index] = cell
	}
	return row, nil
}

func resultCell(kind CellKind, raw []byte) (Cell, error) {
	if raw == nil {
		return Cell{Kind: CellNull}, nil
	}
	switch kind {
	case CellBoolean:
		switch string(raw) {
		case "t":
			return Cell{Kind: kind, Text: "true"}, nil
		case "f":
			return Cell{Kind: kind, Text: "false"}, nil
		}
	case CellJSON:
		canonical, err := CanonicalJSON(raw)
		if err != nil {
			return Cell{}, err
		}
		return Cell{Kind: kind, Text: string(canonical)}, nil
	case CellBytes:
		text, ok := strings.CutPrefix(string(raw), `\x`)
		if !ok {
			return Cell{}, errors.New("unexpected bytea text format")
		}
		decoded, err := hex.DecodeString(text)
		if err != nil {
			return Cell{}, err
		}
		return Cell{Kind: kind, Text: base64.StdEncoding.EncodeToString(decoded)}, nil
	}
	return Cell{Kind: kind, Text: string(raw)}, nil
}
