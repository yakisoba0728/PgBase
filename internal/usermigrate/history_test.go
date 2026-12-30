package usermigrate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestHistoryAndCleanupShareOrderedRetiredEntries(t *testing.T) {
	callback := func(context.Context, pgx.Tx) error { return nil }
	manifest := []Migration{
		{ID: "1000_one", Revision: [32]byte{1}, Up: callback, Down: callback},
		{ID: "2000_two", Revision: [32]byte{2}, Up: callback, Down: callback},
		{ID: "3000_three", Revision: [32]byte{3}, Up: callback, Down: callback},
	}
	runner, err := New(nil, manifest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	appliedAt := time.Unix(123, 0).UTC()
	ledger := map[string]storedEntry{
		"4000_retired": {revision: []byte{4}},
		"1500_retired": {revision: []byte{5}, appliedAt: appliedAt, executionMS: 12},
		"2000_two":     {revision: manifest[1].Revision[:]},
		"3000_three":   {revision: []byte{9}},
	}
	entries := runner.historyEntries(ledger)
	wantStates := []HistoryState{HistoryPending, HistoryOnly, HistorySourceGap, HistoryChecksumMismatch, HistoryOnly}
	if len(entries) != len(wantStates) {
		t.Fatalf("history length = %d", len(entries))
	}
	for i, entry := range entries {
		if entry.State != wantStates[i] || i > 0 && entries[i-1].ID >= entry.ID {
			t.Fatalf("history[%d]=%+v", i, entry)
		}
	}
	retired := runner.appendRetired([]HistoryEntry{}, ledger)
	if len(retired) != 2 || retired[0].ID != entries[1].ID || retired[1].ID != entries[4].ID ||
		retired[0].SourceRevision != nil || !retired[0].AppliedAt.Equal(appliedAt) || retired[0].ExecutionMS != 12 {
		t.Fatalf("retired rows=%+v", retired)
	}
	retired[0].AppliedRevision[0] = 0
	entries[0].SourceRevision[0] = 0
	if ledger["1500_retired"].revision[0] != 5 || entries[1].AppliedRevision[0] != 5 || runner.migrations[0].Revision[0] != 1 {
		t.Fatal("history result aliases the ledger or manifest")
	}
}

type migrationLockTx struct {
	pgx.Tx
	calls  []string
	failAt int
	err    error
}

func (tx *migrationLockTx) Exec(_ context.Context, stmt string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, stmt)
	if len(tx.calls) == tx.failAt {
		return pgconn.CommandTag{}, tx.err
	}
	if len(args) != 0 && (len(args) != 2 || args[0] != userMigrationLock || args[1] != schemaWriterLock) {
		return pgconn.CommandTag{}, errors.New("incorrect advisory lock order")
	}
	return pgconn.CommandTag{}, nil
}

func TestMigrationLockPreparationStopsAtFirstFailure(t *testing.T) {
	want := []string{
		"set local lock_timeout='5s'; set local statement_timeout=0",
		"select pg_advisory_xact_lock($1),pg_advisory_xact_lock($2)",
	}
	for _, failAt := range []int{0, 1, 2} {
		tx := &migrationLockTx{failAt: failAt, err: errors.New("failed lock")}
		err := prepareMigration(context.Background(), tx)
		if failAt == 0 && err != nil || failAt != 0 && !errors.Is(err, tx.err) {
			t.Fatalf("failAt=%d err=%v", failAt, err)
		}
		count := len(want)
		if failAt != 0 {
			count = failAt
		}
		if !slices.Equal(tx.calls, want[:count]) {
			t.Fatalf("failAt=%d calls=%v", failAt, tx.calls)
		}
	}
	cleanup := &migrationLockTx{}
	if err := lockMigrationWriters(context.Background(), cleanup); err != nil || !slices.Equal(cleanup.calls, want[1:]) {
		t.Fatalf("cleanup locks=%v err=%v", cleanup.calls, err)
	}
}

func TestZeroRollbackLimitNeedsNoPool(t *testing.T) {
	var runner *Runner
	results, err := runner.DownN(context.Background(), 0)
	if err != nil || results == nil || len(results) != 0 {
		t.Fatalf("results=%v error=%v", results, err)
	}
}
