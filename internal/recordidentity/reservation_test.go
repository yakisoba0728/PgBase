package recordidentity

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type reservationDB struct {
	DB
	collisions int
	err        error
	calls      int
	query      string
	args       []any
}

func (db *reservationDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.calls++
	db.query, db.args = query, args
	if db.calls <= db.collisions {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	return pgconn.NewCommandTag("INSERT 0 1"), db.err
}

func TestReservationRetriesOnlyGeneratedCollisions(t *testing.T) {
	service := New(nil)
	id := uuid.New()
	collection := schema.Collection{ID: uuid.New(), RecordID: schema.RecordIDPolicy{
		Kind: schema.RecordIDText, MinLength: 1, MaxLength: 16, Pattern: "^[a-zA-Z]+$", AutogeneratePattern: "generated",
	}}
	for _, scope := range []string{"base", "auth"} {
		t.Run(scope, func(t *testing.T) {
			reserve := func(db DB, requested *string) (string, error) {
				if scope == "auth" {
					return service.ReserveAuth(t.Context(), db, collection.ID, id, collection.RecordID, requested)
				}
				return service.Reserve(t.Context(), db, collection, id, requested)
			}
			exact, invalid := "CaseSensitive", "not valid"
			for _, test := range []struct {
				name       string
				requested  *string
				collisions int
				dbErr      error
				want       string
				wantCalls  int
				wantErr    error
			}{
				{"exact", &exact, 0, nil, exact, 1, nil},
				{"invalid", &invalid, 0, nil, "", 0, ErrInvalid},
				{"requested conflict", &exact, 1, nil, "", 1, ErrConflict},
				{"generated retry", nil, 1, nil, "generated", 2, nil},
				{"exhausted", nil, generatedAttempts, nil, "", generatedAttempts, ErrConflict},
				{"stop on error", nil, 0, context.Canceled, "", 1, context.Canceled},
			} {
				t.Run(test.name, func(t *testing.T) {
					db := &reservationDB{collisions: test.collisions, err: test.dbErr}
					got, err := reserve(db, test.requested)
					if got != test.want || !errors.Is(err, test.wantErr) || db.calls != test.wantCalls {
						t.Fatalf("public = %q, error = %v, calls = %d", got, err, db.calls)
					}
					if db.calls > 0 && (!strings.Contains(db.query, "'"+scope+"'") || len(db.args) != 3 || db.args[0] != collection.ID || db.args[1] != id) {
						t.Fatalf("unexpected scope or binding: %s %v", db.query, db.args)
					}
				})
			}
		})
	}
}

func TestUUIDReservationOnlyRegistersAuthPrincipals(t *testing.T) {
	service := New(nil)
	db := &reservationDB{collisions: 1}
	collection := schema.Collection{ID: uuid.New(), RecordID: schema.DefaultRecordIDPolicy()}
	id := uuid.New()
	if got, err := service.Reserve(t.Context(), db, collection, id, nil); err != nil || got != id.String() || db.calls != 0 {
		t.Fatalf("native UUID = %q, %v, calls = %d", got, err, db.calls)
	}
	other := uuid.NewString()
	if _, err := service.ReserveAuth(t.Context(), db, collection.ID, id, collection.RecordID, &other); !errors.Is(err, ErrInvalid) || db.calls != 0 {
		t.Fatalf("mismatched UUID = %v, calls = %d", err, db.calls)
	}
	got, err := service.ReserveAuth(t.Context(), db, collection.ID, id, collection.RecordID, nil)
	if got != id.String() || !errors.Is(err, ErrConflict) || db.calls != 1 || db.args[2] != id.String() {
		t.Fatalf("auth UUID = %q, %v, calls = %d", got, err, db.calls)
	}
}
