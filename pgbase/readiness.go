package pgbase

import (
	"context"
	"sync"
	"time"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

const readinessProbeCacheTTL = 250 * time.Millisecond

type readinessState struct {
	dependencies []api.Readiness
	recorder     observability.Recorder
	probeNow     func() time.Time

	mu        sync.Mutex
	accepting bool
	probe     *readinessProbe
}

// The same slot holds a pending check or its cached result. A lifecycle change
// detaches the slot, so a late result can never make a draining app ready.
type readinessProbe struct {
	pending chan struct{}
	expires time.Time
	err     error
}

func (s *readinessState) Ready(ctx context.Context) error {
	for {
		s.mu.Lock()
		probe := s.probe
		switch {
		case !s.accepting:
			s.mu.Unlock()
			return readinessFailure{components: []string{"http"}}
		case ctx.Err() != nil:
			s.mu.Unlock()
			return ctx.Err()
		case probe != nil && probe.pending != nil:
			pending := probe.pending
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-pending:
			}
		case probe != nil && s.probeTime().Before(probe.expires):
			s.mu.Unlock()
			return probe.err
		default:
			probe = &readinessProbe{pending: make(chan struct{})}
			s.probe = probe
			s.mu.Unlock()
			s.runProbe(ctx, probe)
		}
	}
}

func (s *readinessState) runProbe(ctx context.Context, probe *readinessProbe) {
	// The check belongs to all waiters. A cancelled first caller must not
	// publish its own cancellation to everyone else.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var result *readinessProbe
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.probe == probe {
			// On panic the result is nil. Release waiters and let the panic propagate.
			s.probe = result
			close(probe.pending)
		}
	}()
	err := s.probeDependencies(ctx)
	result = &readinessProbe{err: err, expires: s.probeTime().Add(readinessProbeCacheTTL)}
}

func (s *readinessState) probeDependencies(ctx context.Context) error {
	for _, dependency := range s.dependencies {
		name := "dependency"
		if named, ok := dependency.(interface{ Component() string }); ok {
			name = named.Component()
		}
		err := dependency.Ready(ctx)
		if component, ok := readinessTelemetryComponent(name); ok {
			s.recordReadiness(ctx, component, err == nil)
		}
		if err != nil {
			return readinessFailure{components: []string{name}}
		}
	}
	return nil
}

func (s *readinessState) probeTime() time.Time {
	if s.probeNow != nil {
		return s.probeNow()
	}
	return time.Now()
}

func (s *readinessState) setAccepting(ctx context.Context, accepting bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.accepting = accepting
	if s.probe != nil && s.probe.pending != nil {
		close(s.probe.pending)
	}
	s.probe = nil
	s.mu.Unlock()
	s.recordReadiness(ctx, observability.ReadinessHTTP, accepting)
}

func (s *readinessState) recordReadiness(ctx context.Context, component observability.ReadinessComponent, ready bool) {
	if s != nil && s.recorder != nil {
		s.recorder.Record(ctx, observability.ReadinessEvent(component, ready))
	}
}

func readinessTelemetryComponent(name string) (observability.ReadinessComponent, bool) {
	switch name {
	case "database":
		return observability.ReadinessDatabase, true
	case "migrations":
		return observability.ReadinessMigrations, true
	default:
		return "", false
	}
}

type readinessFunc func(context.Context) error

func (f readinessFunc) Ready(ctx context.Context) error { return f(ctx) }

type namedReadiness struct {
	name  string
	check api.Readiness
}

func (r namedReadiness) Component() string               { return r.name }
func (r namedReadiness) Ready(ctx context.Context) error { return r.check.Ready(ctx) }

type readinessFailure struct{ components []string }

func (e readinessFailure) Error() string        { return "required component is not ready" }
func (e readinessFailure) Components() []string { return append([]string(nil), e.components...) }
