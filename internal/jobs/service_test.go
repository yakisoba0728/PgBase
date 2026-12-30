package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestParseScheduleAcceptsOnlyBoundedSecondIntervals(t *testing.T) {
	for _, test := range []struct {
		schedule string
		want     time.Duration
		valid    bool
	}{
		{"@every 1s", time.Second, true},
		{"@every 24h", 24 * time.Hour, true},
		{"@every 500ms", 0, false},
		{"@every 25h", 0, false},
		{"0 * * * *", 0, false},
	} {
		got, err := ParseSchedule(test.schedule)
		if test.valid && (err != nil || got != test.want) {
			t.Fatalf("ParseSchedule(%q) = %v, %v", test.schedule, got, err)
		}
		if !test.valid && !errors.Is(err, ErrInvalidSchedule) {
			t.Fatalf("ParseSchedule(%q) error = %v", test.schedule, err)
		}
	}
}

func TestCalendarScheduleNextIsDeterministicAcrossDST(t *testing.T) {
	schedule, err := ParseScheduleInLocation("30 2 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// The spring-forward day has no 02:30, so the next occurrence is the
	// following civil day rather than an invented or duplicated instant.
	after := time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)
	want := time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC)
	if got := schedule.Next(after); !got.Equal(want) {
		t.Fatalf("spring next = %s, want %s", got, want)
	}

	hourly, err := ParseScheduleInLocation("30 1 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	fall := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	first := hourly.Next(fall)
	if second := hourly.Next(first); !second.After(first) {
		t.Fatalf("fall next did not advance: %s then %s", first, second)
	}
}

func TestCalendarScheduleRejectsTimezoneAndExtendedCron(t *testing.T) {
	for _, test := range []struct{ expression, timezone string }{
		{"0 0 * * *", "Mars/Base"},
		{"0 0 0 * * *", "UTC"},
		{"CRON_TZ=UTC", "UTC"},
		{"TZ=UTC", "UTC"},
	} {
		if _, err := ParseScheduleInLocation(test.expression, test.timezone); !errors.Is(err, ErrInvalidSchedule) {
			t.Fatalf("%q %q: %v", test.expression, test.timezone, err)
		}
	}
}

func TestCalendarScheduleRejectsDatesThatNeverOccur(t *testing.T) {
	for _, expression := range []string{"0 0 31 2 *", "0 0 31 4 *"} {
		if _, err := ParseScheduleInLocation(expression, "UTC"); !errors.Is(err, ErrInvalidSchedule) {
			t.Errorf("ParseScheduleInLocation(%q) = %v, want invalid schedule", expression, err)
		}
	}
	if _, err := ParseScheduleInLocation("0 0 29 2 *", "UTC"); err != nil {
		t.Fatalf("leap day should remain valid: %v", err)
	}
}

func TestInvokeContainsPanicAndPreservesHandlerError(t *testing.T) {
	job := Job{ID: uuid.New(), Name: "test"}
	want := errors.New("handler failed")
	if err := invoke(context.Background(), func(context.Context, Job) error { return want }, job); !errors.Is(err, want) {
		t.Fatalf("handler error = %v", err)
	}
	if err := invoke(context.Background(), func(context.Context, Job) error { panic("boom") }, job); err == nil {
		t.Fatal("panic was not contained")
	}
}

func TestInvokeSkipsCanceledJobAndPreservesInterruptedOutcome(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := invoke(ctx, func(context.Context, Job) error {
		t.Fatal("started handler after cancellation")
		return nil
	}, Job{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("already canceled job = %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	if err := invoke(ctx, func(context.Context, Job) error {
		cancel()
		return nil
	}, Job{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted job = %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	want := errors.New("could not finish write")
	if err := invoke(ctx, func(context.Context, Job) error {
		cancel()
		return want
	}, Job{}); !errors.Is(err, want) {
		t.Fatalf("interrupted handler error = %v", err)
	}
}

func TestRegistryRejectsDuplicateNames(t *testing.T) {
	registry := NewRegistry()
	handler := func(context.Context, Job) error { return nil }
	if err := registry.Register("cleanup", handler); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("cleanup", handler); !errors.Is(err, ErrDuplicateHandler) {
		t.Fatalf("duplicate registration error = %v", err)
	}
}

func TestRegistryDoesNotPublishAnUncommittedHandler(t *testing.T) {
	registry := NewRegistry()
	handler := func(context.Context, Job) error { return nil }
	err := registry.registerAfter("cleanup", handler, func() error {
		if _, found := registry.handler("cleanup"); found || len(registry.names()) != 0 {
			t.Fatal("worker can claim the job before its schedule is ready")
		}
		if err := registry.Register("cleanup", handler); !errors.Is(err, ErrDuplicateHandler) {
			t.Fatalf("reservation lost: %v", err)
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("registration error = %v", err)
	}
	if err := registry.Register("cleanup", handler); err != nil {
		t.Fatalf("failed registration kept its reservation: %v", err)
	}
}

func TestEveryScheduleValidatesItsTimezone(t *testing.T) {
	for _, expression := range []string{"@every 1s", "0 0 * * *"} {
		for _, zone := range []string{"Mars/Base", ""} {
			if _, err := ParseScheduleInLocation(expression, zone); !errors.Is(err, ErrInvalidSchedule) {
				t.Fatalf("%q/%q=%v", expression, zone, err)
			}
		}
	}
}

func TestRegistryReleasesReservationWhenPreparationPanics(t *testing.T) {
	registry := NewRegistry()
	handler := func(context.Context, Job) error { return nil }
	func() {
		defer func() {
			if recover() != "preparation failed" {
				t.Fatal("registration did not propagate the preparation panic")
			}
		}()
		_ = registry.registerAfter("cleanup", handler, func() error { panic("preparation failed") })
	}()
	if _, ok := registry.handler("cleanup"); ok {
		t.Fatal("failed handler was published")
	}
	if err := registry.Register("cleanup", handler); err != nil {
		t.Fatal(err)
	}
}

func TestHeartbeatStopsBeforeCompletionAndPreservesLeaseLoss(t *testing.T) {
	t.Run("renewal in progress at completion", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		started := make(chan struct{})
		finished := make(chan struct{})
		err := invokeWithHeartbeat(ctx, func(runCtx context.Context, _ Job) error {
			select {
			case <-started:
				return nil
			case <-runCtx.Done():
				return runCtx.Err()
			}
		}, Job{}, time.Millisecond, func(renewCtx context.Context) error {
			close(started)
			<-renewCtx.Done()
			close(finished)
			return renewCtx.Err()
		})
		if err != nil {
			t.Fatalf("heartbeat stop changed the result: %v", err)
		}
		select {
		case <-finished:
		default:
			t.Fatal("claim completed while renewal was running")
		}
	})
	t.Run("handler and renewal fail", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		lost := errors.New("lease lost")
		failed := errors.New("handler stopped")
		err := invokeWithHeartbeat(ctx, func(runCtx context.Context, _ Job) error {
			<-runCtx.Done()
			return failed
		}, Job{}, time.Millisecond, func(context.Context) error { return lost })
		if !errors.Is(err, lost) || !errors.Is(err, failed) {
			t.Fatalf("lost cause: %v", err)
		}
	})
}
