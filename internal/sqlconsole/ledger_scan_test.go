package sqlconsole

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type executionScanFunc func(...any) error

func (f executionScanFunc) Scan(dest ...any) error { return f(dest...) }

func TestScanDurableExecutionKeepsNullableMetadata(t *testing.T) {
	id := uuid.New()
	created := time.Unix(123456, 0).UTC()
	finished := created.Add(time.Second)
	expires := finished.Add(ResultTTL)
	state, code := "40001", "commit_unknown"
	row := executionScanFunc(func(dest ...any) error {
		if len(dest) != 14 {
			t.Fatalf("scan destinations = %d", len(dest))
		}
		*dest[0].(*uuid.UUID) = id
		*dest[1].(*Mode) = ModeWrite
		*dest[2].(*bool) = true
		*dest[3].(*Status) = StatusUnknown
		*dest[4].(*time.Time) = created
		*dest[5].(**time.Time) = nil
		*dest[6].(**time.Time) = &finished
		*dest[7].(**time.Time) = &expires
		*dest[8].(*int) = 2
		*dest[9].(*int64) = 3
		*dest[10].(*int) = 120
		*dest[11].(**string) = &state
		*dest[12].(**string) = &code
		*dest[13].(**bool) = nil
		return nil
	})
	got, err := scanDurableExecution(row)
	if err != nil || got.ID != id || got.Mode != ModeWrite || got.Status != StatusUnknown ||
		!got.StartedAt.IsZero() || got.CreatedAt != created || got.FinishedAt != finished || got.ResultUntil != expires {
		t.Fatalf("execution = %+v, error = %v", got, err)
	}
	if result := got.Result; result == nil || !result.DryRun || result.Committed != nil ||
		result.Rows != 2 || result.AffectedRows != 3 || result.Bytes != 120 {
		t.Fatalf("summary = %+v", got.Result)
	}
	if got.Failure == nil || *got.Failure != (Failure{Code: code, SQLState: state, Message: failureMessage(code)}) {
		t.Fatalf("failure = %+v", got.Failure)
	}
}

func TestScanDurableExecutionOmitsUnfinishedAndFailedScans(t *testing.T) {
	row := executionScanFunc(func(dest ...any) error {
		*dest[3].(*Status) = StatusRunning
		return nil
	})
	got, err := scanDurableExecution(row)
	if err != nil || got.Result != nil || got.Failure != nil {
		t.Fatalf("running execution = %+v, error = %v", got, err)
	}
	failure := errors.New("scan failed")
	got, err = scanDurableExecution(executionScanFunc(func(dest ...any) error {
		*dest[3].(*Status) = StatusSucceeded
		return failure
	}))
	if !errors.Is(err, failure) || got != (Execution{}) {
		t.Fatalf("failed scan = %+v, error = %v", got, err)
	}
}
