package api

import (
	"context"
	"io"
	"net/http"
	"time"
)

// responseMargin is the time reserved between the domain deadline and the
// server's write deadline. A schema apply that finishes at the very edge of
// its window still has to marshal and deliver its response, and a write
// deadline that expires first would turn a committed apply into a transport
// failure the client cannot tell from a rollback.
const responseMargin = 5 * time.Second
const backupTransferTimeout = 30 * time.Minute

// Managed-file uploads and downloads, multipart batches and public static
// files can be far larger than the server's fixed read and write timeouts can
// move on an ordinary client link. One long fixed window would let a stalled
// peer hold the connection for its whole length, so the transfer policy rolls
// the connection deadlines forward while bytes keep moving instead: a request
// body must deliver transferProgressBytes per transferIdleTimeout, every
// response write must drain within transferIdleTimeout, and transferTimeout
// caps the whole exchange the way backupTransferTimeout caps a backup.
const (
	transferIdleTimeout   = 30 * time.Second
	transferProgressBytes = 64 << 10
	transferTimeout       = 30 * time.Minute
)

// The domain context is what reaches the schema service and, through it, the
// pgx transaction, so the database stops working at the same moment the caller
// stops waiting.
func applyDeadline(policy deadlinePolicy, schemaApplyTimeout time.Duration, next http.Handler) http.Handler {
	if policy == deadlineDefault {
		return next
	}
	if policy == deadlineTransfer {
		return applyTransferDeadline(transferIdleTimeout, transferTimeout, next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeout := schemaApplyTimeout
		if policy == deadlineBackupTransfer {
			timeout = backupTransferTimeout
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		controller := http.NewResponseController(w)
		if policy == deadlineBackupTransfer {
			if err := controller.SetReadDeadline(deadline); err != nil {
				writeDeadlineUnavailable(w, r, "backup_transfer_unavailable", "Backup transfer is unavailable")
				return
			}
		}
		// Set the write deadline before anything can be written. A failure
		// here means the response could be cut off mid-body later, which for
		// a committed DDL is worse than refusing the request outright, so it
		// ends the request before any header, body or domain call happens.
		if err := controller.SetWriteDeadline(deadline.Add(responseMargin)); err != nil {
			code, message := "schema_apply_unavailable", "Schema apply is unavailable"
			if policy == deadlineBackupTransfer {
				code, message = "backup_transfer_unavailable", "Backup transfer is unavailable"
			}
			writeDeadlineUnavailable(w, r, code, message)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// applyTransferDeadline installs the rolling transfer deadlines. The read
// deadline is only managed for a request that carries a body: for a bodiless
// request the server is already running its background connection read, and a
// deadline set under it would cancel the request context when it fired.
func applyTransferDeadline(idle, maximum time.Duration, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), maximum)
		defer cancel()
		limit, _ := ctx.Deadline()
		clock := transferClock{idle: idle, limit: limit.Add(responseMargin)}
		controller := http.NewResponseController(w)
		// Unlike schema apply, a transfer has nothing to protect by refusing:
		// a writer that cannot move deadlines (an embedder's test recorder or
		// a wrapper without Unwrap) has no server timeouts this policy could
		// lift, so the request is served as it was before the policy existed.
		if err := controller.SetWriteDeadline(clock.next()); err != nil {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 &&
			controller.SetReadDeadline(clock.next()) == nil {
			r.Body = &transferBody{ReadCloser: r.Body, controller: controller, clock: clock}
		}
		writer := &transferWriter{ResponseWriter: w, controller: controller, clock: clock}
		// The server flushes what the handler left buffered after it returns,
		// and that flush must not inherit a deadline which lapsed while the
		// handler worked between writes.
		defer writer.extend()
		next.ServeHTTP(writer, r.WithContext(ctx))
	})
}

type transferClock struct {
	idle  time.Duration
	limit time.Time
}

func (c transferClock) next() time.Time {
	next := time.Now().Add(c.idle)
	if next.After(c.limit) {
		return c.limit
	}
	return next
}

// transferBody moves the read deadline forward once the client has delivered
// transferProgressBytes since the last move, so a slow but progressing upload
// keeps going while a client dripping a few bytes per window is still cut off.
// It stops touching the deadline at the first error: the read that reaches the
// end of the body hands the connection to the server's background read, which
// clears the deadline and must never see a new one.
type transferBody struct {
	io.ReadCloser
	controller *http.ResponseController
	clock      transferClock
	progress   int
	done       bool
}

func (b *transferBody) Read(p []byte) (int, error) {
	if b.done {
		return b.ReadCloser.Read(p)
	}
	if b.progress >= transferProgressBytes {
		b.progress = 0
		_ = b.controller.SetReadDeadline(b.clock.next())
	}
	n, err := b.ReadCloser.Read(p)
	b.progress += n
	if err != nil {
		b.done = true
	}
	return n, err
}

// transferWriter gives every response write its own idle window, so a client
// that keeps draining the body is never cut off by the server's fixed write
// timeout while one that stops reading still is.
type transferWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	clock      transferClock
}

func (w *transferWriter) extend() { _ = w.controller.SetWriteDeadline(w.clock.next()) }

func (w *transferWriter) WriteHeader(status int) {
	w.extend()
	w.ResponseWriter.WriteHeader(status)
}

func (w *transferWriter) Write(p []byte) (int, error) {
	w.extend()
	return w.ResponseWriter.Write(p)
}

func (w *transferWriter) FlushError() error {
	w.extend()
	return w.controller.Flush()
}

func (w *transferWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func writeDeadlineUnavailable(w http.ResponseWriter, r *http.Request, code, message string) {
	w.Header().Set("Retry-After", "1")
	writeAPIError(w, r, APIError{Status: http.StatusServiceUnavailable, Code: code, Message: message})
}
