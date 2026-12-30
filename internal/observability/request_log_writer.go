package observability

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (l *RequestLog) Flush(ctx context.Context) error {
	if l == nil || l.flush == nil {
		return nil
	}
	if l.closed.Load() {
		return ErrRequestLogClosed
	}
	ack := make(chan error, 1)
	select {
	case l.flush <- ack:
	case <-l.done:
		return ErrRequestLogClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-ack:
		return err
	case <-l.done:
		select {
		case err := <-ack:
			return err
		default:
			return ErrRequestLogClosed
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *RequestLog) Shutdown(ctx context.Context) error {
	if l == nil || l.stop == nil {
		return nil
	}
	l.lifecycle.Lock()
	if !l.closed.Swap(true) {
		close(l.stop)
	}
	l.lifecycle.Unlock()
	select {
	case <-l.done:
		return l.shutdownErr
	default:
	}
	select {
	case <-l.done:
		return l.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *RequestLog) writeLoop() {
	defer close(l.done)
	timer := time.NewTimer(l.options.FlushInterval)
	defer timer.Stop()
	writer := requestBatchWriter{
		pending: make([]RequestEntry, 0, l.options.BatchSize),
		persist: l.writeBatch,
	}
	for {
		select {
		case e := <-l.queue:
			_ = writer.add(e)
		case ack := <-l.flush:
			ack <- writer.flush(l.queue)
		case <-l.stop:
			l.shutdownErr = writer.flush(l.queue)
			return
		case <-timer.C:
			_ = writer.flush(l.queue)
			timer.Reset(l.options.FlushInterval)
		}
	}
}

// Only the writer goroutine consumes the queue and owns the batch buffer.
type requestBatchWriter struct {
	pending []RequestEntry
	persist func(context.Context, []RequestEntry) error
}

func (w *requestBatchWriter) add(entry RequestEntry) error {
	w.pending = append(w.pending, entry)
	if len(w.pending) == cap(w.pending) {
		return w.writePending()
	}
	return nil
}

func (w *requestBatchWriter) writePending() error {
	if len(w.pending) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := w.persist(ctx, w.pending)
	clear(w.pending)
	w.pending = w.pending[:0]
	return err
}

func (w *requestBatchWriter) flush(queue <-chan RequestEntry) error {
	// Capture the FIFO depth once. Traffic arriving during persistence
	// belongs to a later flush and must not delay this acknowledgement.
	var failures []error
	for range len(queue) {
		if err := w.add(<-queue); err != nil {
			failures = append(failures, err)
		}
	}
	if err := w.writePending(); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// requestLogWriteOptions commits a batch and its cleanup without waiting for
// a WAL flush. A database crash can lose only the last best-effort diagnostic
// batches, like a full queue would. The isolation stays read committed so the
// cleanup still rechecks the settings revision after waiting.
var requestLogWriteOptions = pgx.TxOptions{BeginQuery: "begin; set local synchronous_commit = off"}

type requestLogExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// writeBatch counts every entry it could not store as dropped.
func (l *RequestLog) writeBatch(ctx context.Context, entries []RequestEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var pruneErr error
	var pruned int64
	var pruneStarted time.Time
	failed := l.pool.InTx(ctx, requestLogWriteOptions, func(tx pgx.Tx) error {
		if err := insertEntries(ctx, tx, entries); err != nil {
			return err
		}
		pruneStarted = time.Now()
		pruned, pruneErr = l.pruneAfterInsert(ctx, tx)
		return nil
	})
	if failed == nil {
		l.observePrune(ctx, pruneStarted, pruned, pruneErr)
		return pruneErr
	}
	if len(entries) == 1 || ctx.Err() != nil {
		l.dropped.Add(uint64(len(entries)))
		return failed
	}
	return l.retryEntries(ctx, entries)
}

// Retry row by row so one malformed entry cannot lose the rest of the batch.
func (l *RequestLog) retryEntries(ctx context.Context, entries []RequestEntry) error {
	var failed error
	for index := range entries {
		if err := insertEntries(ctx, l.pool, entries[index:index+1]); err != nil {
			l.dropped.Add(1)
			failed = err
		}
	}
	pruneStarted := time.Now()
	pruned, pruneErr := l.prune(ctx, l.pool, l.options.MaximumRows)
	l.observePrune(ctx, pruneStarted, pruned, pruneErr)
	return errors.Join(failed, pruneErr)
}

func insertEntries(ctx context.Context, db requestLogExecutor, entries []RequestEntry) error {
	values := make([]any, 0, len(entries)*8)
	var q strings.Builder
	q.WriteString(`INSERT INTO pgbase_meta.request_logs(occurred_at,method,route,status,duration_ms,client_ip,auth_kind,auth_id) VALUES `)
	for i, e := range entries {
		if i > 0 {
			q.WriteByte(',')
		}
		b := i * 8
		fmt.Fprintf(&q, "($%d,$%d,$%d,$%d,$%d,nullif($%d,'')::inet,nullif($%d,''),nullif($%d,'')::uuid)", b+1, b+2, b+3, b+4, b+5, b+6, b+7, b+8)
		values = append(values, e.At, e.Method, e.Route, e.Status, e.DurationMS, e.ClientIP, e.AuthKind, e.AuthID)
	}
	_, err := db.Exec(ctx, q.String(), values...)
	return err
}
