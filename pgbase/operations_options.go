package pgbase

import (
	"context"
	"time"
)

// OperationsOptions controls the durable HTTP request diagnostic window.
// Only method, registered route template, status, duration, and timestamp are
// retained; request headers, raw URLs, query strings, and bodies are excluded.
//
// Scheduled job run history is bounded the same way: JobRunRetention is the
// age limit (30 days when zero) and JobRunMaximumRows the number of newest runs
// kept per job (1,000 when zero).
//
// RealtimeOutboxRetention is how long a delivered record mutation event stays
// in pgbase_meta.record_outbox after delivery (7 days when zero). It must be at
// least the 24-hour realtime replay window. Pending and dead deliveries are
// never removed by retention; audit events are kept indefinitely.
type OperationsOptions struct {
	RequestLogRetention     time.Duration
	RequestLogMaximumRows   int
	RequestLogQueueCapacity int
	JobRunRetention         time.Duration
	JobRunMaximumRows       int
	RealtimeOutboxRetention time.Duration
}

// JobRegistry is the public runtime surface for adding and removing handlers.
// Removing a handler first disables its durable definition. Definitions remain
// stored so administrator schedule edits survive process restarts.
type JobRegistry interface {
	RegisterJob(context.Context, ScheduledJob) error
	RemoveJob(context.Context, string) error
}
