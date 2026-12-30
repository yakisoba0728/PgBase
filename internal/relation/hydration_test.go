package relation

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type hydrationStream struct {
	pgx.Rows
	data        [][]any
	query       string
	arguments   []any
	read, scans int
	closed      bool
	err         error
}

func (s *hydrationStream) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	s.query, s.arguments = query, args
	return s, nil
}

func (s *hydrationStream) Next() bool {
	if s.read >= len(s.data) {
		return false
	}
	s.read++
	return true
}

func (s *hydrationStream) Scan(dest ...any) error {
	s.scans++
	values := s.data[s.read-1]
	if len(dest) != len(values) {
		return fmt.Errorf("got %d scan destinations for %d values", len(dest), len(values))
	}
	for i, value := range values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

func (s *hydrationStream) Close()     { s.closed = true }
func (s *hydrationStream) Err() error { return s.err }

func TestBatchAndReplayHydrateInTheSameFieldAndTargetOrder(t *testing.T) {
	bindings := mustCodecBindings(t)
	source, first, second := uuid.New(), uuid.New(), uuid.New()
	ids := []uuid.UUID{source}
	batch := &hydrationStream{data: [][]any{
		{0, source, second, 0}, {0, source, first, 1}, {1, source, second, 0},
	}}
	records := map[uuid.UUID]map[string]any{source: {"tags": []string{"old"}}}
	used, err := bindings.HydrateFieldsBounded(t.Context(), batch, ids, records, []string{"labels", "tags"}, 3)
	if err != nil || used != 3 || !batch.closed || !reflect.DeepEqual(batch.arguments, []any{ids, 4}) {
		t.Fatalf("batch used = %d, error = %v, closed = %t, arguments = %v", used, err, batch.closed, batch.arguments)
	}
	want := map[string]any{"tags": []string{second.String(), first.String()}, "labels": []string{second.String()}}
	if !reflect.DeepEqual(records[source], want) {
		t.Fatalf("batch = %v", records[source])
	}

	// The second record is deliberately undecodable. Stopping after the first
	// visit must not inspect it or replace the successfully visited result.
	replay := &hydrationStream{data: [][]any{
		{source, source, int64(1),
			[]pgtype.Int4{{Valid: true}, {Valid: true}, {Valid: true, Int32: 1}},
			[]pgtype.UUID{{Valid: true, Bytes: second}, {Valid: true, Bytes: first}, {Valid: true, Bytes: second}},
			[]pgtype.Int4{{Valid: true}, {Valid: true, Int32: 1}, {Valid: true}}},
		{},
	}}
	visited, err := bindings.ReplayHydratedSequential(t.Context(), replay, []uuid.UUID{source, uuid.New()},
		func(row pgx.Row) (uuid.UUID, map[string]any, error) {
			var id uuid.UUID
			err := row.Scan(&id)
			return id, map[string]any{"tags": []string{}, "labels": []string{}}, err
		},
		func(id uuid.UUID, record map[string]any) bool {
			if id != source || !reflect.DeepEqual(record, want) {
				t.Fatalf("replay id = %s, record = %v", id, record)
			}
			return false
		})
	if err != nil || visited != 1 || !replay.closed || replay.scans != 1 {
		t.Fatalf("visited = %d, error = %v, closed = %t, scans = %d", visited, err, replay.closed, replay.scans)
	}
}

func TestHydrationProjectionExcludesUnselectedJunctions(t *testing.T) {
	bindings := mustCodecBindings(t)
	source := uuid.New()
	ids := []uuid.UUID{source}
	records := map[uuid.UUID]map[string]any{source: {"tags": "untouched"}}
	for _, names := range [][]string{nil, {}, {"labels", "labels"}, {"owner"}, {"missing"}} {
		stream := &hydrationStream{}
		used, err := bindings.HydrateFieldsBounded(t.Context(), stream, ids, records, names, 1)
		if len(names) == 0 && err != nil || len(names) > 0 && !errors.Is(err, ErrInvalidBinding) || used != 0 || stream.query != "" {
			t.Fatalf("names = %v, used = %d, error = %v, query = %q", names, used, err, stream.query)
		}
	}
	stream := &hydrationStream{}
	used, err := bindings.HydrateFieldsBounded(t.Context(), stream, ids, records, []string{"labels"}, 0)
	if err != nil || used != 0 || !stream.closed || strings.Contains(stream.query, bindings.multiple[0].storageSQL) ||
		!strings.Contains(stream.query, bindings.multiple[1].storageSQL) ||
		!reflect.DeepEqual(records[source], map[string]any{"tags": "untouched", "labels": []string{}}) {
		t.Fatalf("projection used = %d, error = %v, query = %q, records = %v", used, err, stream.query, records)
	}
}

func TestHydrationPositionGapsDeferToOverflowAndStreamErrors(t *testing.T) {
	bindings := mustCodecBindings(t)
	source, target := uuid.New(), uuid.New()
	gap := []any{0, source, target, 1}
	for _, test := range []struct {
		name            string
		data            [][]any
		streamErr, want error
	}{
		{"position gap", [][]any{gap}, nil, ErrInvalidStoredValue},
		{"overflow before scanning probe", [][]any{gap, {}}, nil, ErrHydrationBudgetExceeded},
		{"failed stream", [][]any{gap}, context.Canceled, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			stream := &hydrationStream{data: test.data, err: test.streamErr}
			used, err := bindings.HydrateBounded(t.Context(), stream, []uuid.UUID{source}, map[uuid.UUID]map[string]any{}, 1)
			if !errors.Is(err, test.want) || used != len(test.data) || stream.scans != 1 || !stream.closed {
				t.Fatalf("used = %d, error = %v, scans = %d, closed = %t", used, err, stream.scans, stream.closed)
			}
		})
	}
}

func TestReplayRejectsInconsistentStoredMetadata(t *testing.T) {
	fields := mustCodecBindings(t).multiple
	for _, test := range []struct {
		name   string
		change func(*replayMetadata, map[string]any)
	}{
		{"different array lengths", func(m *replayMetadata, _ map[string]any) { m.positions = nil }},
		{"null ordinal", func(m *replayMetadata, _ map[string]any) { m.fieldOrdinals[0].Valid = false }},
		{"out-of-range ordinal", func(m *replayMetadata, _ map[string]any) { m.fieldOrdinals[1].Int32 = 2 }},
		{"reversed ordinals", func(m *replayMetadata, _ map[string]any) {
			m.fieldOrdinals[0], m.fieldOrdinals[1] = m.fieldOrdinals[1], m.fieldOrdinals[0]
		}},
		{"nil target", func(m *replayMetadata, _ map[string]any) { m.targetIDs[0].Bytes = uuid.Nil }},
		{"missing position", func(m *replayMetadata, _ map[string]any) { m.positions[1].Valid = false }},
		{"gap", func(m *replayMetadata, _ map[string]any) { m.positions[0].Int32 = 1 }},
		{"required field empty", func(m *replayMetadata, _ map[string]any) { m.fieldOrdinals[0].Int32 = 1; m.positions[1].Int32 = 1 }},
		{"pre-populated field", func(_ *replayMetadata, record map[string]any) { record["tags"] = []string{"old"} }},
		{"missing placeholder", func(_ *replayMetadata, record map[string]any) { delete(record, "labels") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := replayMetadata{
				fieldOrdinals: []pgtype.Int4{{Valid: true}, {Valid: true, Int32: 1}},
				targetIDs:     []pgtype.UUID{{Valid: true, Bytes: uuid.New()}, {Valid: true, Bytes: uuid.New()}},
				positions:     []pgtype.Int4{{Valid: true}, {Valid: true}},
			}
			record := map[string]any{"tags": []string{}, "labels": []string{}}
			test.change(&m, record)
			if m.hydrate(fields, record) {
				t.Fatalf("invalid metadata produced %v", record)
			}
		})
	}
}
