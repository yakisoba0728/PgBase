package pgbase

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

func TestReadinessProbeOnlyPublishesProbeOwnedComponents(t *testing.T) {
	recorder := &appTelemetryRecorder{}
	state := &readinessState{
		recorder: recorder,
		dependencies: []api.Readiness{
			namedReadiness{name: "database", check: readinessFunc(func(context.Context) error { return nil })},
			namedReadiness{name: "migrations", check: readinessFunc(func(context.Context) error { return nil })},
			namedReadiness{name: "schema", check: readinessFunc(func(context.Context) error { return nil })},
		},
	}
	state.accepting = true
	if err := state.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}

	events := recorder.snapshot()
	if len(events) != 2 || events[0].ReadinessComponent() != observability.ReadinessDatabase || events[1].ReadinessComponent() != observability.ReadinessMigrations {
		t.Fatalf("readiness probe events = %#v, want only database and migrations", events)
	}
}

func TestReadinessProbeCoalescesConcurrentCallers(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	state := &readinessState{dependencies: []api.Readiness{readinessFunc(func(context.Context) error {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return nil
	})}}
	state.accepting = true

	const workers = 32
	start := make(chan struct{})
	errorsByWorker := make(chan error, workers)
	var workersDone sync.WaitGroup
	workersDone.Add(workers)
	for range workers {
		go func() {
			defer workersDone.Done()
			<-start
			errorsByWorker <- state.Ready(context.Background())
		}()
	}
	close(start)
	<-entered
	close(release)
	workersDone.Wait()
	close(errorsByWorker)
	for err := range errorsByWorker {
		if err != nil {
			t.Error(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("dependency calls = %d, want 1", got)
	}
}

func TestReadinessProbeCachesErrorsOnlyUntilTheBoundedTTL(t *testing.T) {
	now := time.Unix(10, 0)
	var calls atomic.Int32
	state := &readinessState{
		probeNow: func() time.Time { return now },
		dependencies: []api.Readiness{readinessFunc(func(context.Context) error {
			if calls.Add(1) == 1 {
				return errors.New("database unavailable")
			}
			return nil
		})},
	}
	state.accepting = true

	for range 2 {
		if err := state.Ready(context.Background()); err == nil {
			t.Fatal("cached failed readiness probe returned nil")
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("dependency calls inside TTL = %d, want 1", got)
	}
	now = now.Add(readinessProbeCacheTTL)
	if err := state.Ready(context.Background()); err != nil {
		t.Fatalf("readiness after TTL: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("dependency calls after TTL = %d, want 2", got)
	}
}

func TestReadinessShutdownOverridesACachedSuccessImmediately(t *testing.T) {
	var calls atomic.Int32
	state := &readinessState{dependencies: []api.Readiness{readinessFunc(func(context.Context) error {
		calls.Add(1)
		return nil
	})}}
	state.accepting = true
	if err := state.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	state.setAccepting(context.Background(), false)
	err := state.Ready(context.Background())
	var failure readinessFailure
	if !errors.As(err, &failure) || !reflect.DeepEqual(failure.Components(), []string{"http"}) {
		t.Fatalf("shutdown readiness = %#v, want HTTP not ready", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("dependency calls after shutdown = %d, want 1", got)
	}
}

func TestReadinessProbeDoesNotPublishRequestCancellation(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	state := &readinessState{dependencies: []api.Readiness{readinessFunc(func(context.Context) error {
		calls.Add(1)
		close(entered)
		<-release
		return nil
	})}}
	state.accepting = true

	requestContext, cancelRequest := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() { firstDone <- state.Ready(requestContext) }()
	<-entered
	cancelRequest()
	secondDone := make(chan error, 1)
	go func() { secondDone <- state.Ready(context.Background()) }()
	close(release)
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller error = %v, want context.Canceled", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("dependency calls = %d, want the surviving shared probe only", got)
	}
}

func TestReadinessProbePanicPropagatesAndDoesNotWedgeCache(t *testing.T) {
	var calls atomic.Int32
	state := &readinessState{dependencies: []api.Readiness{readinessFunc(func(context.Context) error {
		if calls.Add(1) == 1 {
			panic("readiness probe panic")
		}
		return nil
	})}}
	state.accepting = true

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = state.Ready(context.Background())
	}()
	if recovered != "readiness probe panic" {
		t.Fatalf("recovered value = %#v, want readiness probe panic", recovered)
	}

	if err := state.Ready(context.Background()); err != nil {
		t.Fatalf("readiness after panic: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("dependency calls = %d, want 2", got)
	}
}

type appTelemetryRecorder struct {
	mu     sync.Mutex
	events []observability.Event
}

func (r *appTelemetryRecorder) Record(_ context.Context, event observability.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *appTelemetryRecorder) snapshot() []observability.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]observability.Event(nil), r.events...)
}

func TestReadinessChangeReleasesWaitersAndDiscardsAnEarlierProbe(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	state := &readinessState{accepting: true, dependencies: []api.Readiness{
		readinessFunc(func(context.Context) error {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
				return nil
			}
			return errors.New("database offline")
		}),
	}}
	first := make(chan error, 1)
	go func() { first <- state.Ready(t.Context()) }()
	<-entered
	state.mu.Lock()
	wait := state.probe.pending
	state.mu.Unlock()
	state.setAccepting(t.Context(), false)
	select {
	case <-wait:
	default:
		t.Error("a waiter is still blocked on a check from before shutdown")
	}
	state.setAccepting(t.Context(), true)
	if state.Ready(t.Context()) == nil {
		t.Error("expected a fresh probe to report the database outage")
	}
	close(release)
	if err := <-first; err == nil {
		t.Error("an earlier probe republished a stale success")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("dependencies probed %d times, want one check per lifecycle", got)
	}
}
