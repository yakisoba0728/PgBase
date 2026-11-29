//go:build integration

package query

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	keysetExplainRows = 100_000
	// The cursor sits deep in the order: a continuation that cannot seek the
	// index has to read and discard every one of these earlier rows.
	keysetExplainAnchorPosition = 80_000
	keysetExplainPageLimit      = 50
	// A seeking scan discards at most the anchor's own key ties; the filter
	// form this replaced discarded the anchor position's worth of rows.
	keysetExplainMaximumRemovedRows = keysetExplainPageLimit + 1
)

type keysetExplainEnvelope struct {
	Plan keysetExplainNode `json:"Plan"`
}

type keysetExplainNode struct {
	NodeType          string              `json:"Node Type"`
	RelationName      string              `json:"Relation Name"`
	IndexName         string              `json:"Index Name"`
	IndexCond         string              `json:"Index Cond"`
	Filter            string              `json:"Filter"`
	ActualRows        float64             `json:"Actual Rows"`
	RowsRemovedFilter float64             `json:"Rows Removed by Filter"`
	Plans             []keysetExplainNode `json:"Plans"`
}

// TestKeysetContinuationSeeksTheOrderIndex walks to a cursor deep in a large
// collection and asserts that the next page seeks the order index at the
// cursor (an Index Cond on the leading key) instead of filtering every row
// before it, for the default order, its descending form and a required
// indexed field.
func TestKeysetContinuationSeeksTheOrderIndex(t *testing.T) {
	_, pool, schemas, _ := newR0QueryServiceTest(t)
	ctx := context.Background()
	collection := applyR0QueryCollection(t, schemas, schema.CreateCollectionInput{
		Name: "keyset_explain_records",
		Fields: []schema.FieldInput{
			{Name: "rank", Type: schema.TypeInteger, Required: true, Indexed: true},
		},
	})
	// The fixture is bulk-loaded on one connection without the service's
	// statement timeout, which a shared, busy test server can exceed.
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Exec(ctx, "SET max_parallel_workers_per_gather = 0"); err != nil {
		t.Fatal(err)
	}
	table := pgx.Identifier{"app", collection.TableName}.Sanitize()
	if tag, err := connection.Exec(ctx, `INSERT INTO `+table+` (id, created_at, updated_at, rank)
		SELECT md5('keyset-explain-' || value::text)::uuid,
			'2020-01-01 00:00:00+00'::timestamptz + (value / 2) * interval '1 millisecond',
			'2020-01-01 00:00:00+00'::timestamptz,
			value % 5000
		FROM generate_series(1, $1::integer) AS generated(value)`, keysetExplainRows); err != nil {
		t.Fatal(err)
	} else if tag.RowsAffected() != keysetExplainRows {
		t.Fatalf("fixture rows = %d, want %d", tag.RowsAffected(), keysetExplainRows)
	}
	if _, err := connection.Exec(ctx, "ANALYZE "+table); err != nil {
		t.Fatal(err)
	}
	catalog, err := schemas.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		sort    string
		columns []string
		order   string
	}{
		{sort: "", columns: []string{"created_at", "id"}, order: `"created_at" ASC, "id" ASC`},
		{sort: "-created_at", columns: []string{"created_at", "id"}, order: `"created_at" DESC, "id" DESC`},
		{sort: "rank", columns: []string{"rank", "id"}, order: `"rank" ASC, "id" ASC`},
	} {
		t.Run("sort="+test.sort, func(t *testing.T) {
			requested, err := parseSort(test.sort)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := compileRelationListPlan(catalog, catalog.Collections[collection.Name], nil, effectiveSortKeys(requested))
			if err != nil {
				t.Fatal(err)
			}
			// Read the anchor row and the row that must open the next page
			// straight from the table in the same order.
			rows, err := connection.Query(ctx, `SELECT `+strings.Join(quotedColumns(test.columns), ", ")+`, id::text AS row_id FROM `+table+
				` ORDER BY `+test.order+` OFFSET $1 LIMIT 2`, keysetExplainAnchorPosition-1)
			if err != nil {
				t.Fatal(err)
			}
			var anchor []json.RawMessage
			var nextID string
			for index := 0; rows.Next(); index++ {
				values, err := rows.Values()
				if err != nil {
					rows.Close()
					t.Fatal(err)
				}
				if index == 0 {
					anchor = keysetExplainCursorValues(t, values[:len(test.columns)])
				} else {
					nextID = values[len(values)-1].(string)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil || anchor == nil || nextID == "" {
				t.Fatalf("anchor rows err=%v anchor=%v next=%q", err, anchor, nextID)
			}

			statement, err := plan.statement(&pageBoundary{Values: anchor}, keysetExplainPageLimit)
			if err != nil {
				t.Fatal(err)
			}
			var firstID string
			if err := connection.QueryRow(ctx, "SELECT id::text FROM ("+statement.SQL+") AS page LIMIT 1", statement.Args...).Scan(&firstID); err != nil {
				t.Fatal(err)
			}
			if firstID != nextID {
				t.Fatalf("continuation opened at %s, want the row after the anchor %s", firstID, nextID)
			}

			var raw []byte
			if err := connection.QueryRow(ctx,
				"EXPLAIN (ANALYZE, FORMAT JSON, COSTS OFF, TIMING OFF, SUMMARY OFF) "+statement.SQL,
				statement.Args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var explained []keysetExplainEnvelope
			if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
				t.Fatalf("decode EXPLAIN = %v envelopes=%d raw=%s", err, len(explained), raw)
			}
			scan := keysetFindExplainNode(explained[0].Plan, func(node keysetExplainNode) bool {
				return node.RelationName == collection.TableName
			})
			if scan == nil || !strings.HasPrefix(scan.NodeType, "Index") {
				t.Fatalf("root scan = %#v, want an index scan; plan=%s", scan, raw)
			}
			if !strings.Contains(scan.IndexCond, test.columns[0]) {
				t.Fatalf("index scan %s has Index Cond %q, want a bound on %s; plan=%s",
					scan.IndexName, scan.IndexCond, test.columns[0], raw)
			}
			if scan.RowsRemovedFilter > keysetExplainMaximumRemovedRows {
				t.Fatalf("scan discarded %v rows before the page, want at most %d; plan=%s",
					scan.RowsRemovedFilter, keysetExplainMaximumRemovedRows, raw)
			}
			if sortNode := keysetFindExplainNode(explained[0].Plan, func(node keysetExplainNode) bool {
				return node.NodeType == "Sort"
			}); sortNode != nil {
				t.Fatalf("plan sorts instead of reading the order index: %s", raw)
			}
		})
	}
}

func quotedColumns(columns []string) []string {
	quotedNames := make([]string, len(columns))
	for index, column := range columns {
		quotedNames[index] = quoted(column)
	}
	return quotedNames
}

func keysetExplainCursorValues(t *testing.T, values []any) []json.RawMessage {
	t.Helper()
	encoded := make([]json.RawMessage, len(values))
	for index, value := range values {
		switch typed := value.(type) {
		case time.Time:
			value = typed.UTC().Format(time.RFC3339Nano)
		case [16]byte:
			value = fmt.Sprintf("%x-%x-%x-%x-%x", typed[0:4], typed[4:6], typed[6:8], typed[8:10], typed[10:16])
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		encoded[index] = raw
	}
	return encoded
}

func keysetFindExplainNode(root keysetExplainNode, match func(keysetExplainNode) bool) *keysetExplainNode {
	if match(root) {
		copy := root
		return &copy
	}
	for _, child := range root.Plans {
		if found := keysetFindExplainNode(child, match); found != nil {
			return found
		}
	}
	return nil
}
