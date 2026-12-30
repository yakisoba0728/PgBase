package observability

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yakisoba0728/PgBase/internal/database"
)

const recentRequestCapacity = 1000

// DefaultRequestLogMaximumRows is the row cap applied when none is configured.
const DefaultRequestLogMaximumRows = 100_000

var ErrRequestLogNotFound = errors.New("request log entry not found")
var ErrRequestLogClosed = errors.New("request log is shut down")

type RequestLogOptions struct {
	Retention                             time.Duration
	MaximumRows, QueueCapacity, BatchSize int
	FlushInterval                         time.Duration
	// RuntimeRetention returns the age limit and revision of one settings snapshot.
	RuntimeRetention func() (time.Duration, int64)
	// Logger receives the warning when cleanup fails and the notice when it
	// recovers. Nil discards them.
	Logger *slog.Logger
	// Recorder receives one request_log_prune operation event per cleanup.
	Recorder Recorder

	pruneRows int
}

func (o RequestLogOptions) normalized() RequestLogOptions {
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.MaximumRows <= 0 {
		o.MaximumRows = DefaultRequestLogMaximumRows
	}
	if o.QueueCapacity <= 0 {
		o.QueueCapacity = 4096
	}
	if o.BatchSize <= 0 || o.BatchSize > o.QueueCapacity {
		o.BatchSize = min(128, o.QueueCapacity)
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = time.Second
	}
	if o.pruneRows <= 0 {
		o.pruneRows = defaultRequestLogPruneRows
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return o
}

// RequestLog always maintains the previous 1,000-entry ring. NewRequestLog
// persists entries through a bounded asynchronous writer when configured.
type RequestLog struct {
	mu          sync.RWMutex
	entries     [recentRequestCapacity]RequestEntry
	sequence    uint64
	pool        *database.Pool
	options     RequestLogOptions
	queue       chan RequestEntry
	flush       chan chan error
	stop        chan struct{}
	shutdownErr error
	done        chan struct{}
	dropped     atomic.Uint64
	closed      atomic.Bool
	lifecycle   sync.RWMutex

	pruneMu       sync.Mutex
	pruneFailures int       // guarded by pruneMu: consecutive failed cleanups
	pruneWarnedAt time.Time // guarded by pruneMu
}

type RequestEntry struct {
	ID         uint64    `json:"id"`
	At         time.Time `json:"at"`
	Method     string    `json:"method"`
	Route      string    `json:"route"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"durationMs"`
	ClientIP   string    `json:"clientIP,omitempty"`
	AuthKind   string    `json:"authKind,omitempty"`
	AuthID     string    `json:"authID,omitempty"`
}

type RequestPage struct {
	Items      []RequestEntry `json:"items"`
	NextBefore uint64         `json:"nextBefore,omitempty"`
	OldestID   uint64         `json:"oldestId"`
}

type RequestFilter struct {
	Before        uint64
	StatusClass   int
	Method, Route string
	// Query is a case-insensitive substring of the route, client IP or auth
	// identity.
	Query    string
	From, To *time.Time
	Limit    int
}

type RequestStatistics struct {
	Total             uint64            `json:"total"`
	Dropped           uint64            `json:"dropped"`
	OldestAt          *time.Time        `json:"oldestAt,omitempty"`
	NewestAt          *time.Time        `json:"newestAt,omitempty"`
	AverageDurationMS float64           `json:"averageDurationMs"`
	StatusClasses     map[string]uint64 `json:"statusClasses"`
}

// NewRequestLog starts persistence when a pool is supplied. A nil pool
// keeps the same in-memory history as a zero-value RequestLog.
func NewRequestLog(pool *database.Pool, options RequestLogOptions) *RequestLog {
	options = options.normalized()
	l := &RequestLog{pool: pool, options: options}
	if pool != nil {
		l.queue = make(chan RequestEntry, options.QueueCapacity)
		l.flush = make(chan chan error)
		l.stop = make(chan struct{})
		l.done = make(chan struct{})
		go l.writeLoop()
	}
	return l
}

func (l *RequestLog) Record(method, route string, status int, elapsed time.Duration) {
	l.RecordContext(method, route, status, elapsed, "", "", "")
}

func (l *RequestLog) RecordContext(method, route string, status int, elapsed time.Duration, clientIP, authKind, authID string) {
	if l == nil {
		return
	}
	if len(method) > 16 {
		method = "OTHER"
	}
	if len(route) > 256 {
		route = "unmatched"
	}
	e := RequestEntry{At: time.Now().UTC(), Method: method, Route: route, Status: status, DurationMS: elapsed.Milliseconds(), ClientIP: clientIP, AuthKind: authKind, AuthID: authID}
	l.mu.Lock()
	l.sequence++
	e.ID = l.sequence
	l.entries[(l.sequence-1)%recentRequestCapacity] = e
	l.mu.Unlock()
	if l.queue != nil && !l.closed.Load() {
		l.lifecycle.RLock()
		defer l.lifecycle.RUnlock()
		if l.closed.Load() {
			l.dropped.Add(1)
			return
		}
		select {
		case l.queue <- e:
		default:
			l.dropped.Add(1)
		}
	}
}

func (l *RequestLog) Dropped() uint64 {
	if l == nil {
		return 0
	}
	return l.dropped.Load()
}

func (l *RequestLog) Page(before uint64, statusClass int) RequestPage {
	return l.searchRecent(RequestFilter{Before: before, StatusClass: statusClass, Limit: 50})
}

func (l *RequestLog) Truncate(ctx context.Context) error {
	if l.pool != nil {
		if err := l.Flush(ctx); err != nil {
			return err
		}
		_, err := l.pool.Exec(ctx, `TRUNCATE pgbase_meta.request_logs RESTART IDENTITY`)
		return err
	}
	l.mu.Lock()
	l.entries = [recentRequestCapacity]RequestEntry{}
	l.sequence = 0
	l.mu.Unlock()
	return nil
}
