package membership

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCommittedResultIsolatedAcrossCommitRetries(t *testing.T) {
	commitErr := errors.New("commit failed")
	for _, tc := range []struct {
		name      string
		lastError error
		want      int
	}{
		{"retry commits", nil, 2},
		{"retry fails", commitErr, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			run := func(_ context.Context, options pgx.TxOptions, fn func(pgx.Tx) error) error {
				attempts++
				if options.IsoLevel != pgx.RepeatableRead {
					t.Fatalf("attempt %d lost isolation", attempts)
				}
				if err := fn(nil); err != nil {
					return err
				}
				if attempts == 1 {
					return &pgconn.PgError{Code: "40001"}
				}
				return tc.lastError
			}
			got, err := runCommitted(context.Background(), run, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(pgx.Tx) (int, error) {
				return attempts, nil
			})
			if attempts != 2 || got != tc.want || err != tc.lastError {
				t.Fatalf("attempts=%d result=%d error=%v", attempts, got, err)
			}
		})
	}
}

func TestInstallationEvidenceRejectsPartialOrUnknownHistory(t *testing.T) {
	for mask := range 32 {
		var evidence installationEvidence
		targets := evidence.scanTargets(nil)
		for i := range 5 {
			*targets[i].(*bool) = mask&(1<<i) != 0
		}
		*targets[5].(*int64) = 7
		*targets[6].(*bool) = true
		want := installationInvalid
		if mask == 0 {
			want = installationPreMigration
		} else if mask == 31 {
			want = installationComplete
		}
		if evidence.state() != want || evidence.complete(9) != (mask == 31) {
			t.Fatalf("mask=%b state=%v complete=%t", mask, evidence.state(), evidence.complete(9))
		}
		if evidence.complete(6) {
			t.Fatal("accepted more history rows than known migrations")
		}
		evidence.historyMatches = false
		if evidence.complete(9) {
			t.Fatal("accepted mismatched history")
		}
	}
}

func TestBackfillAssignsContiguousOrdinalsOnlyToLiveKeys(t *testing.T) {
	a, b, c := uuid.UUID{1}, uuid.UUID{2}, uuid.UUID{3}
	keys := []recordKey{{id: a}, {id: b}, {id: c}}
	collection := backfillCollection{lastAssigned: 10}
	ids, ordinals := collection.assignOrdinals(keys, map[uuid.UUID]struct{}{a: {}, c: {}})
	if !slices.Equal(ids, []uuid.UUID{a, c}) || !slices.Equal(ordinals, []int64{11, 12}) || collection.lastAssigned != 12 {
		t.Fatalf("ids=%v ordinals=%v last=%d", ids, ordinals, collection.lastAssigned)
	}
	ids, ordinals = collection.assignOrdinals(keys, nil)
	if len(ids) != 0 || len(ordinals) != 0 || collection.lastAssigned != 12 {
		t.Fatalf("deleted keys consumed ordinals %v", ordinals)
	}
}
