//go:build integration

package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/observability"
)

type jobRecorder struct {
	mu     sync.Mutex
	events []observability.Event
}

func (r *jobRecorder) Record(_ context.Context, event observability.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func TestJobRunsAreReportedWithoutTheirNames(t *testing.T) {
	ctx := context.Background()
	pool := jobsTestPool(t)
	insertJob(t, pool, "succeeds", "@every 1h")
	insertJob(t, pool, "fails", "@every 1h")
	registry := NewRegistry()
	if err := registry.Register("succeeds", func(context.Context, Job) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("fails", func(context.Context, Job) error { return errors.New("handler failed") }); err != nil {
		t.Fatal(err)
	}
	recorder := &jobRecorder{}
	runner := NewServiceWithOptions(pool, registry, nil, Options{Recorder: recorder})
	// Each pass claims one due job.
	for range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	outcomes := map[observability.Outcome]int{}
	for _, event := range recorder.events {
		if event.Operation() != observability.OperationJobRun || event.Component() != observability.ComponentJobs {
			t.Fatalf("unexpected event %s/%s", event.Component(), event.Operation())
		}
		outcomes[event.Outcome()]++
	}
	if len(recorder.events) != 2 || outcomes[observability.OutcomeSuccess] != 1 || outcomes[observability.OutcomeFailure] != 1 {
		t.Fatalf("job run outcomes = %v", outcomes)
	}
}
