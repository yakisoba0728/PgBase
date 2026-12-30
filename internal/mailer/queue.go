package mailer

import (
	"context"
	"sync"
	"time"
)

// Queue runs mail work off the request path. A request that may or may not
// lead to mail, such as a password reset for an address that may be unknown,
// hands the whole lookup-and-send to the queue, so its response time does not
// depend on the account or on the mail server. Work is bounded: at most
// workers jobs run at once and at most capacity are accepted but unfinished;
// beyond that Go refuses the job rather than blocking the caller. Jobs live
// only in memory and are lost if the process stops before they run.
type Queue struct {
	workers int
	timeout time.Duration

	mu       sync.Mutex
	closed   bool
	active   int // running plus pending
	pending  chan mailJob
	idle     chan struct{} // closed when the last accepted job finishes
	panicked func(context.Context)
}

type mailJob struct {
	ctx context.Context
	run func(context.Context)
}

// NewQueue returns a queue that runs at most workers jobs at once, holds at
// most capacity unfinished jobs and gives each one timeout to complete.
func NewQueue(workers, capacity int, timeout time.Duration) *Queue {
	workers = max(workers, 1)
	capacity = max(capacity, workers)
	if timeout <= 0 {
		timeout = time.Minute
	}
	return &Queue{workers: workers, pending: make(chan mailJob, capacity-workers), timeout: timeout}
}

// Go accepts job without waiting for it and reports whether it was accepted.
// The job's context keeps the values of ctx but not its cancellation, so it
// outlives the request that queued it. The timeout starts when a worker is
// available. A panicking job is contained.
func (q *Queue) Go(ctx context.Context, job func(context.Context)) bool {
	if q == nil || job == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.active >= q.workers+cap(q.pending) {
		return false
	}
	work := mailJob{ctx: context.WithoutCancel(ctx), run: job}
	if q.active == 0 {
		q.idle = make(chan struct{})
	}
	q.active++
	if q.active <= q.workers {
		go q.execute(work, q.panicked)
	} else {
		// Only jobs beyond the worker limit occupy the buffer. Admission
		// and handoff both hold mu, so an accepted job always has space.
		q.pending <- work
	}
	return true
}

func (q *Queue) execute(work mailJob, panicked func(context.Context)) {
	defer q.finish()
	ctx, cancel := context.WithTimeout(work.ctx, q.timeout)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil && panicked != nil {
			panicked(ctx)
		}
	}()
	work.run(ctx)
}

// OnPanic sets a function told about each contained job panic, so a crashing
// mail job is visible to the operator. Call it before the first Go.
func (q *Queue) OnPanic(observe func(context.Context)) {
	if q != nil {
		q.mu.Lock()
		q.panicked = observe
		q.mu.Unlock()
	}
}

func (q *Queue) finish() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.active--
	if len(q.pending) > 0 {
		// Hand the slot directly to the next accepted job, including
		// during shutdown. Waiting jobs need no goroutine or timer.
		go q.execute(<-q.pending, q.panicked)
	} else if q.active == 0 {
		close(q.idle)
	}
}

// Wait blocks until every accepted job has finished or ctx ends.
func (q *Queue) Wait(ctx context.Context) error {
	return q.wait(ctx, false)
}

// Close stops accepting jobs and waits like Wait for the accepted ones.
func (q *Queue) Close(ctx context.Context) error {
	return q.wait(ctx, true)
}

func (q *Queue) wait(ctx context.Context, closeQueue bool) error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	if closeQueue {
		q.closed = true
	}
	if q.active == 0 {
		q.mu.Unlock()
		return nil
	}
	idle := q.idle
	q.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
