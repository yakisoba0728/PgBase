package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/observability"
)

type claimRecorder []observability.Event

func (r *claimRecorder) Record(_ context.Context, event observability.Event) { *r = append(*r, event) }

func TestExecuteClaimReportsOnlyAttemptedHandlers(t *testing.T) {
	var recorder claimRecorder
	s := NewServiceWithOptions(nil, nil, nil, Options{Recorder: &recorder})
	s.backupHeartbeat = time.Hour
	for _, name := range []string{"job", ManagedBackupName} {
		if err := s.registry.Register(name, func(ctx context.Context, job Job) error {
			if job.Name != ManagedBackupName {
				t.Fatal("started an expired or canceled job")
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("backup has no execution deadline")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.executeClaim(t.Context(), claimedJob{}); err == nil || len(recorder) != 0 {
		t.Fatalf("unregistered handler: err=%v events=%d", err, len(recorder))
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for i, tc := range []struct {
		ctx     context.Context
		name    string
		timeout time.Duration
		err     error
		outcome observability.Outcome
	}{
		{t.Context(), "job", 0, context.DeadlineExceeded, observability.OutcomeFailure},
		{canceled, "job", time.Hour, context.Canceled, observability.OutcomeCanceled},
		{t.Context(), ManagedBackupName, 0, nil, observability.OutcomeSuccess},
	} {
		s.timeout = tc.timeout
		err := s.executeClaim(tc.ctx, claimedJob{Job: Job{Name: tc.name}})
		if !errors.Is(err, tc.err) || len(recorder) != i+1 || recorder[i].Operation() != observability.OperationJobRun || recorder[i].Outcome() != tc.outcome {
			t.Fatalf("claim %d: err=%v events=%+v", i, err, recorder)
		}
	}
}
