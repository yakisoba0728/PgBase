package jobs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Handler func(context.Context, Job) error

type Job struct {
	ID              uuid.UUID
	Name            string
	Schedule        string
	FenceGeneration int64
	ScheduledAt     time.Time
}

type Registry struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

func NewRegistry() *Registry { return &Registry{handlers: make(map[string]Handler)} }

func (r *Registry) Register(name string, handler Handler) error {
	return r.registerAfter(name, handler, nil)
}

// Reserve a name while its schedule is persisted. Readers skip the nil
// reservation so a failed registration can never run a previously stored job.
func (r *Registry) registerAfter(name string, handler Handler, prepare func() error) error {
	if strings.TrimSpace(name) == "" || handler == nil {
		return fmt.Errorf("register job handler: %w", ErrInvalidSchedule)
	}
	r.mu.Lock()
	if _, exists := r.handlers[name]; exists {
		r.mu.Unlock()
		return fmt.Errorf("register %q: %w", name, ErrDuplicateHandler)
	}
	if prepare == nil {
		r.handlers[name] = handler
		r.mu.Unlock()
		return nil
	}
	r.handlers[name] = nil
	r.mu.Unlock()

	// Publish only on a normal, successful return. A failed or panicking
	// persistence callback must release its reservation for the next attempt.
	prepared := false
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if prepared {
			r.handlers[name] = handler
		} else {
			delete(r.handlers, name)
		}
	}()
	if err := prepare(); err != nil {
		return err
	}
	prepared = true
	return nil
}

func (r *Registry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handlers[name] == nil {
		return false
	}
	delete(r.handlers, name)
	return true
}

func (r *Registry) handler(name string) (Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	handler := r.handlers[name]
	return handler, handler != nil
}

func (r *Registry) names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.handlers))
	for name, handler := range r.handlers {
		if handler != nil {
			names = append(names, name)
		}
	}
	return names
}
