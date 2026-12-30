package sqlconsole

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type statementRows struct {
	pgx.Rows
	fields  []pgconn.FieldDescription
	values  [][][]byte
	command string
	err     error
	read    int
	closes  int
}

func (r *statementRows) FieldDescriptions() []pgconn.FieldDescription { return r.fields }
func (r *statementRows) RawValues() [][]byte                          { return r.values[r.read-1] }
func (r *statementRows) Close()                                       { r.closes++ }
func (r *statementRows) Err() error                                   { return r.err }
func (r *statementRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag(r.command) }
func (r *statementRows) Next() bool {
	if r.read >= len(r.values) {
		return false
	}
	r.read++
	return true
}

func TestScanStatementRowsPreservesPositionsAndWireSize(t *testing.T) {
	rows := &statementRows{
		fields: []pgconn.FieldDescription{
			{Name: "same", DataTypeOID: pgtype.TextOID},
			{Name: "same", DataTypeOID: pgtype.Int8OID},
			{Name: "flag", DataTypeOID: pgtype.BoolOID},
			{Name: "data", DataTypeOID: pgtype.JSONBOID},
			{Name: "body", DataTypeOID: pgtype.ByteaOID},
			{Name: "day", DataTypeOID: pgtype.DateOID},
		},
		command: "SELECT 2",
		values: [][][]byte{
			{[]byte("<&>"), []byte("9007199254740993"), []byte("t"), []byte(`{ "n": 1 }`), []byte(`\x00ff`), []byte("2026-04-01")},
			{[]byte(""), nil, []byte("f"), nil, []byte(`\x`), nil},
		},
	}
	want := [][]Cell{
		{{CellString, "<&>"}, {CellInteger, "9007199254740993"}, {CellBoolean, "true"}, {CellJSON, `{"n":1}`}, {CellBytes, "AP8="}, {CellTemporal, "2026-04-01"}},
		{{Kind: CellString}, {Kind: CellNull}, {CellBoolean, "false"}, {Kind: CellNull}, {Kind: CellBytes}, {Kind: CellNull}},
	}
	total := Result{Rows: MaximumResultRows - len(want), Bytes: MaximumResultBytes, AffectedRows: 12}
	for _, row := range want {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		total.Bytes -= len(encoded)
	}
	got, err := scanStatementRows(rows, pgtype.NewMap(), StatementSelect, &total)
	if err != nil || rows.closes != 1 {
		t.Fatalf("scan error = %v, closes = %d", err, rows.closes)
	}
	if len(got.Columns) != len(rows.fields) || got.Columns[0] != (Column{"same", pgtype.TextOID, "text"}) ||
		got.Columns[1] != (Column{"same", pgtype.Int8OID, "int8"}) {
		t.Fatalf("columns = %+v", got.Columns)
	}
	if got.Command != rows.command || !reflect.DeepEqual(got.Rows, want) || got.AffectedRows != 0 {
		t.Fatalf("statement = %+v", got)
	}
	if total.Rows != MaximumResultRows || total.Bytes != MaximumResultBytes || total.AffectedRows != 12 {
		t.Fatalf("totals = %+v", total)
	}
}

func TestScanStatementRowsRejectsBeforeChargingInvalidRows(t *testing.T) {
	streamErr := errors.New("stream failure")
	column := []pgconn.FieldDescription{{DataTypeOID: pgtype.Int4OID}}
	valid := [][][]byte{{[]byte("42")}}
	for _, test := range []struct {
		name  string
		rows  statementRows
		total Result
		want  error
	}{
		{"too wide", statementRows{fields: make([]pgconn.FieldDescription, MaximumResultColumns+1)}, Result{}, ErrResultLimit},
		{"unknown type without rows", statementRows{fields: []pgconn.FieldDescription{{DataTypeOID: ^uint32(0)}}}, Result{}, nil},
		{"rows", statementRows{fields: column, values: valid}, Result{Rows: MaximumResultRows}, ErrResultLimit},
		{"bytes", statementRows{fields: column, values: valid}, Result{Bytes: MaximumResultBytes - 1}, ErrResultLimit},
		{"malformed value", statementRows{fields: column, values: [][][]byte{{[]byte("1e3")}}}, Result{}, nil},
		{"malformed bytea", statementRows{fields: []pgconn.FieldDescription{{DataTypeOID: pgtype.ByteaOID}}, values: valid}, Result{}, nil},
		{"stream", statementRows{err: streamErr}, Result{}, streamErr},
		{"affected", statementRows{command: "UPDATE 2"}, Result{AffectedRows: MaximumAffectedRows - 1}, ErrAffectedLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			total := test.total
			got, err := scanStatementRows(&test.rows, pgtype.NewMap(), StatementUpdate, &total)
			if err == nil || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if test.rows.closes != 1 || !reflect.DeepEqual(total, test.total) || !reflect.DeepEqual(got, StatementResult{}) {
				t.Fatalf("closes = %d, totals = %+v, statement = %+v", test.rows.closes, total, got)
			}
		})
	}
}

func TestScanStatementRowsSharesAffectedLimit(t *testing.T) {
	total := Result{AffectedRows: MaximumAffectedRows - 3}
	for _, command := range []struct {
		kind StatementKind
		tag  string
	}{{StatementInsert, "INSERT 0 1"}, {StatementUpdate, "UPDATE 1"}, {StatementDelete, "DELETE 1"}} {
		rows := &statementRows{command: command.tag}
		got, err := scanStatementRows(rows, pgtype.NewMap(), command.kind, &total)
		if err != nil || got.Command != command.tag || got.AffectedRows != 1 || rows.closes != 1 {
			t.Fatalf("statement = %+v, error = %v, closes = %d", got, err, rows.closes)
		}
	}
	if total.AffectedRows != MaximumAffectedRows {
		t.Fatalf("affected = %d", total.AffectedRows)
	}
}
