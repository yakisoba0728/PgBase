package migrate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type migrationHistoryTx struct {
	pgx.Tx
	calls   []string
	present bool
}

func (tx *migrationHistoryTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, sql)
	if sql == "select pg_advisory_xact_lock($1)" && (len(args) != 1 || args[0] != advisoryLockKey) {
		return pgconn.CommandTag{}, errors.New("unexpected migration lock")
	}
	return pgconn.CommandTag{}, nil
}

func (tx *migrationHistoryTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	tx.calls = append(tx.calls, sql)
	return historyPresence(tx.present)
}

type historyPresence bool

func (present historyPresence) Scan(dest ...any) error {
	if present {
		name := "pgbase_meta.system_migrations"
		*dest[0].(**string) = &name
	}
	return nil
}

type emptyMigrationRows struct{ pgx.Rows }

func (emptyMigrationRows) Next() bool { return false }
func (emptyMigrationRows) Close()     {}
func (emptyMigrationRows) Err() error { return nil }

func (tx *migrationHistoryTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	tx.calls = append(tx.calls, sql)
	return emptyMigrationRows{}, nil
}

func TestLockedHistoryBootstrapAndQueryOrder(t *testing.T) {
	const probe = "select to_regclass('pgbase_meta.system_migrations')::text"
	const read = "select version, checksum from pgbase_meta.system_migrations"
	for _, tc := range []struct {
		name           string
		exact, present bool
		history        []string
	}{
		{"normal", false, true, []string{bootstrapSQL, read}},
		{"exact with ledger", true, true, []string{probe, read}},
		{"exact before first migration", true, false, []string{probe, bootstrapSQL, read}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tx := &migrationHistoryTx{present: tc.present}
			if err := lockMigrationTransaction(ctx, tx); err != nil {
				t.Fatal(err)
			}
			applied, err := readLockedHistory(ctx, tx, tc.exact)
			if err != nil || len(applied) != 0 {
				t.Fatalf("applied=%v error=%v", applied, err)
			}
			want := append([]string{
				"set local lock_timeout = '5s'",
				"set local statement_timeout = 0",
				"select pg_advisory_xact_lock($1)",
			}, tc.history...)
			if !slices.Equal(tx.calls, want) {
				t.Fatalf("calls=%q, want %q", tx.calls, want)
			}
		})
	}
}
