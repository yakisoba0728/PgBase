package backup

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestOnFinishObservesEveryFinishedJob(t *testing.T) {
	var mu sync.Mutex
	var finished []Job
	manager, err := NewManager(ManagerOptions{
		Directory: t.TempDir(),
		Create:    func(context.Context, string) error { return errors.New("fixture failure") },
		Restore:   func(context.Context, string) error { return nil },
		OnFinish: func(_ context.Context, job Job) {
			mu.Lock()
			defer mu.Unlock()
			finished = append(finished, job)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Shutdown(context.Background()) }()
	job, err := manager.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waitFinalJob(t, manager, job.ID)
	mu.Lock()
	defer mu.Unlock()
	if len(finished) != 1 || finished[0].ID != job.ID || finished[0].Operation != "create" ||
		finished[0].Status != "failed" || finished[0].UpdatedAt.Before(finished[0].CreatedAt) {
		t.Fatalf("finished jobs = %+v", finished)
	}
}
