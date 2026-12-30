package filestore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
)

func TestStagedCopiesShareOneFinalOutcomeAndAdmissionRelease(t *testing.T) {
	operationErr := errors.New("transaction rolled back")
	var finishes, releases atomic.Int32
	file := StagedFile{completion: &stagedCompletion{
		finish: func(err error) {
			if !errors.Is(err, operationErr) {
				t.Errorf("first outcome lost: %v", err)
			}
			finishes.Add(1)
		},
		release: func() { releases.Add(1) },
	}}
	service := &Service{}
	service.CompleteStaged([]StagedFile{file}, operationErr)
	var callers sync.WaitGroup
	for range 16 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			service.CompleteStaged([]StagedFile{file, file}, nil)
		}()
	}
	callers.Wait()
	if finishes.Load() != 1 || releases.Load() != 1 {
		t.Fatalf("completion/release = %d/%d", finishes.Load(), releases.Load())
	}
}

func TestStagedCompletionReleasesAdmissionEvenWhenHookPanics(t *testing.T) {
	released := false
	file := StagedFile{completion: &stagedCompletion{
		finish:  func(error) { panic("hook failed") },
		release: func() { released = true },
	}}
	func() {
		defer func() {
			if recover() != "hook failed" {
				t.Error("hook panic lost")
			}
		}()
		(&Service{}).CompleteStaged([]StagedFile{file}, nil)
	}()
	if !released {
		t.Fatal("hook panic leaked admission")
	}
}

type stageFailureGate struct {
	ObjectStore
	releases int
}

func (g *stageFailureGate) BeginStorageOperation(ctx context.Context) (context.Context, func(), error) {
	return ctx, func() { g.releases++ }, nil
}

func TestStageReleasesAdmissionBeforeHandOff(t *testing.T) {
	for _, name := range []string{"hook failure", "invalid size", "panic"} {
		t.Run(name, func(t *testing.T) {
			gate := &stageFailureGate{}
			hooks := &lifecycle.Registry{}
			failure := errors.New("rejected hook")
			var outcomes []error
			_, err := hooks.On("file.upload", lifecycle.Hook{
				Before: func(context.Context, *lifecycle.Event) error {
					if name == "hook failure" {
						return failure
					}
					return nil
				},
				After: func(_ context.Context, event *lifecycle.Event) { outcomes = append(outcomes, event.Err) },
			})
			if err != nil {
				t.Fatal(err)
			}
			service := &Service{objects: gate, allowed: map[string]struct{}{"text/plain": {}}, options: Options{Hooks: hooks, MaximumBytes: 1, Now: func() time.Time { panic("clock failed") }}}
			input := Upload{Filename: "item.txt", ContentType: "text/plain", Size: 2, Body: strings.NewReader("ok")}
			want := ErrInvalid
			if name == "hook failure" {
				want = failure
			}
			if name == "panic" {
				input.Size = 1
				want = errStagedRollback
			}
			func() {
				defer func() {
					cause := recover()
					if name == "panic" && cause != "clock failed" || name != "panic" && cause != nil {
						t.Fatalf("unexpected panic outcome: %v", cause)
					}
				}()
				_, err := service.Stage(t.Context(), identity.Subject{Kind: identity.User, ID: uuid.New()}, input)
				if !errors.Is(err, want) {
					t.Fatalf("stage error=%v", err)
				}
			}()
			if gate.releases != 1 || len(outcomes) != 1 || !errors.Is(outcomes[0], want) {
				t.Fatalf("releases=%d outcomes=%v", gate.releases, outcomes)
			}
		})
	}
}
