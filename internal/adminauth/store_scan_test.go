package adminauth

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type administratorTestRow func(...any) error

func (scan administratorTestRow) Scan(dest ...any) error { return scan(dest...) }

func TestAdministratorLoginScanKeepsLifecycleStateAndClearsPartialResults(t *testing.T) {
	id := uuid.New()
	created := time.Date(2025, 1, 2, 0, 0, 0, 0, time.FixedZone("source", 3600))
	updated := created.Add(time.Hour)
	var scanErr error
	row := administratorTestRow(func(dest ...any) error {
		*dest[0].(*uuid.UUID) = id
		*dest[1].(*string) = "admin@example.com"
		*dest[2].(*bool) = false
		*dest[3].(*time.Time) = created
		*dest[4].(*time.Time) = updated
		*dest[5].(*string) = "stored"
		return scanErr
	})
	got, hash, err := scanAdministratorLogin(row)
	if err != nil || got.ID != id || got.Email != "admin@example.com" || got.Active || got.CreatedAt != created.UTC() || got.UpdatedAt != updated.UTC() || hash != "stored" {
		t.Fatalf("administrator=%+v err=%v", got, err)
	}
	for _, failure := range []error{pgx.ErrNoRows, errors.New("read failed")} {
		scanErr = failure
		got, hash, err := scanAdministratorLogin(row)
		want := failure
		if failure == pgx.ErrNoRows {
			want = ErrInvalidCredentials
		}
		if !errors.Is(err, want) || got != (Administrator{}) || hash != "" {
			t.Fatalf("partial scan returned account data or incorrect error, err=%v", err)
		}
	}
}
