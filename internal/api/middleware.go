package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/apiratelimit"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

func apiRateLimitMiddleware(limiter *apiratelimit.Service, trusted func() []netip.Prefix, pattern string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address, ok := clientIP(r, currentTrustedProxies(trusted))
		if !ok {
			address = "unknown"
		}
		actor := apiRateLimitActor(r.Context())
		decision, err := limiter.Admit(r.Context(), r.Method, pattern, actor, address)
		if err != nil {
			writeAPIError(w, r, APIError{Status: http.StatusServiceUnavailable, Code: "rate_limit_unavailable", Message: "Rate limit unavailable"})
			return
		}
		if !decision.Allowed {
			w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(decision.RetryAfter.Seconds())), 10))
			writeAPIError(w, r, APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Too many requests"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiRateLimitActor derives the quota audience from the identity already
// admitted by the route policy. Service tokens use their durable token UUID,
// never the bearer credential, so a service request belongs to @auth without
// leaking or making buckets depend on the raw secret.
func apiRateLimitActor(ctx context.Context) string {
	if p, ok := AdminPrincipalFromContext(ctx); ok && p.Administrator.ID != uuid.Nil {
		return "admin:" + p.Administrator.ID.String()
	}
	if p, ok := ctx.Value(userPrincipalKey{}).(authenticatedUser); ok && p.principal.User.ID != uuid.Nil {
		return "user:" + p.principal.User.ID.String()
	}
	if subject, ok := ctx.Value(publicRecordPrincipalKey{}).(identity.Subject); ok && subject.Kind == identity.Service && subject.ID != uuid.Nil {
		return "service:" + subject.ID.String()
	}
	return ""
}

const (
	maxJSONBodyBytes              = 1 << 20
	maximumCredentialRequestBytes = 16 << 10
)

type requestIDKey struct{}
type requestLogContextKey struct{}
type requestLogContext struct {
	clientIP, authKind, authID string
	includeAuth                bool
	skipSuccessActivityLog     bool
	responseAborted            bool
}

// SkipSuccessActivityLog records a request-local opt-out that the access log
// reads after its nested handler returns. Only successful responses are
// skipped; failures remain part of the diagnostic and security trail.
func SkipSuccessActivityLog(ctx context.Context) {
	if metadata, ok := ctx.Value(requestLogContextKey{}).(*requestLogContext); ok && metadata != nil {
		metadata.skipSuccessActivityLog = true
	}
}

func requestID(ctx context.Context) string {
	if value, ok := ctx.Value(requestIDKey{}).(string); ok {
		return value
	}
	return ""
}

func validRequestID(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z') && !(character >= 'A' && character <= 'Z') &&
			!(character >= '0' && character <= '9') && character != '_' && character != '-' {
			return false
		}
	}
	return true
}

func newRequestID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "req_unavailable"
	}
	return "req_" + base64.RawURLEncoding.EncodeToString(bytes[:])
}

func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// recoveryMiddleware answers a panic with the stable internal error. It does
// not buffer: an atomic route is buffered by its own response policy, so a
// panic there unwinds past a buffer that is never committed and this handler
// still writes onto a connection nothing has reached. A passthrough route has
// already streamed whatever it wrote, which is the cost of not buffering it.
func recoveryMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				if metadata, ok := r.Context().Value(requestLogContextKey{}).(*requestLogContext); ok {
					metadata.responseAborted = true
				}
				panic(recovered)
			}
			id := w.Header().Get("X-Request-ID")
			if id == "" {
				id = r.Header.Get("X-Request-ID")
				if !validRequestID(id) {
					id = newRequestID()
				}
				w.Header().Set("X-Request-ID", id)
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
			logger.Error("http handler panicked", "request_id", id)
			writeAPIError(w, r, APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "Internal server error"})
		}()
		next.ServeHTTP(w, r)
	})
}

// errResponseTooLarge reaches the handler that overflowed its cap, so a
// handler learns its write failed at the same moment the router does instead
// of continuing to produce a body nobody will send.
var errResponseTooLarge = errors.New("response exceeds the route response cap")

// applyResponseMode installs the route's response policy. An atomic route is
// buffered whole so its cap is decided before a single byte is committed; a
// passthrough route is handed the connection because its body is a stream
// whose size the router does not own and must not hold.
func applyResponseMode(mode responseMode, next http.Handler) http.Handler {
	if !mode.atomic {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buffered := &bufferedResponseWriter{
			destination: w, header: make(http.Header), maximumBytes: mode.maximumBytes,
		}
		// Deliberately not deferred: a panic must leave the buffer
		// uncommitted so recoveryMiddleware answers on a clean connection.
		next.ServeHTTP(buffered, r)
		if buffered.overflowed {
			writeAPIError(w, r, APIError{
				Status:  http.StatusInternalServerError,
				Code:    "response_too_large",
				Message: "Response exceeds the transport limit",
			})
			return
		}
		buffered.commit(w)
	})
}

type bufferedResponseWriter struct {
	// destination is the writer this buffer will be committed to. It is held
	// so http.ResponseController can still reach the real connection: a
	// handler that needs a write deadline has to set it on the connection,
	// not on the buffer that will later be copied to it.
	destination http.ResponseWriter
	header      http.Header
	body        bytes.Buffer
	status      int
	// maximumBytes is the cap the route declared. Zero leaves the buffer
	// unbounded, which only a caller that already owns the body may ask for.
	maximumBytes int
	overflowed   bool
}

func (w *bufferedResponseWriter) Header() http.Header { return w.header }

func (w *bufferedResponseWriter) Unwrap() http.ResponseWriter { return w.destination }

// Flush is a no-op so http.ResponseController.Flush cannot walk Unwrap to the
// real connection and commit a header for a body this buffer has not yet
// decided to send.
func (w *bufferedResponseWriter) Flush() {}

func (w *bufferedResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *bufferedResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.overflowed {
		return 0, errResponseTooLarge
	}
	// Measured before appending, so the buffer never grows past the cap. A cap
	// checked afterwards would already have paid the memory it exists to
	// refuse.
	if w.maximumBytes > 0 && w.body.Len()+len(body) > w.maximumBytes {
		w.overflowed = true
		w.body.Reset()
		return 0, errResponseTooLarge
	}
	return w.body.Write(body)
}

func (w *bufferedResponseWriter) commit(destination http.ResponseWriter) {
	for name, values := range w.header {
		for _, value := range values {
			destination.Header().Add(name, value)
		}
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	destination.WriteHeader(status)
	_, _ = destination.Write(w.body.Bytes())
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

// Unwrap exposes the real connection writer so http.ResponseController can
// still reach capabilities this wrapper does not implement, such as the write
// deadline the schema apply route sets. Without it every wrapped route loses
// those capabilities silently.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func accessLogMiddleware(logger *slog.Logger, settings *runtimesettings.Controller, trustedProxies func() []netip.Prefix, next http.Handler, logs ...*observability.RequestLog) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configured := runtimesettings.Default().Logs
		if settings != nil {
			configured = settings.Get().Logs
		}
		metadata := &requestLogContext{includeAuth: configured.IncludeAuth}
		if configured.IncludeIP {
			// "unknown" is not an inet value and would fail the whole durable batch.
			if address, ok := clientIP(r, trustedProxies()); ok && address != "unknown" {
				metadata.clientIP = address
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), requestLogContextKey{}, metadata))
		started := time.Now()
		response := &statusWriter{ResponseWriter: w}
		defer func() {
			// A client that disconnected is recorded as 499, not as the 500
			// its failed handler wrote to a connection nobody reads.
			status := observability.RecordedHTTPStatus(r.Context(), response.status, metadata.responseAborted)
			succeeded := status >= http.StatusOK && status < http.StatusBadRequest
			if metadata.skipSuccessActivityLog && succeeded {
				return
			}
			for _, log := range logs {
				// The process log still carries these; only the stored request
				// log an operator browses leaves them out.
				if succeeded && routineRequest(r.Method, requestRoute(r)) {
					break
				}
				log.RecordContext(r.Method, requestRoute(r), status, time.Since(started), metadata.clientIP, metadata.authKind, metadata.authID)
			}
			attrs := []any{"request_id", requestID(r.Context()), "method", r.Method, "route", requestRoute(r), "status", status, "duration_ms", time.Since(started).Milliseconds()}
			if metadata.clientIP != "" {
				attrs = append(attrs, "client_ip", metadata.clientIP)
			}
			if metadata.authID != "" {
				attrs = append(attrs, "auth_kind", metadata.authKind, "auth_id", metadata.authID)
			}
			if metadata.responseAborted {
				attrs = append(attrs, "response_aborted", true)
			}
			switch configured.Level {
			case "debug":
				logger.Debug("http request", attrs...)
			case "warn":
				logger.Warn("http request", attrs...)
			case "error":
				logger.Error("http request", attrs...)
			default:
				logger.Info("http request", attrs...)
			}
		}()
		next.ServeHTTP(response, r)
	})
}

// routineRequest reports the requests the server and its own console make to
// themselves: health probes and the administrator UI's reads. Logged on every
// probe and page load they bury the application's traffic, so only their
// failures are kept. Mutations, sign-ins and reads that move data out (schema
// export, file content, backup downloads) stay in the log.
func routineRequest(method, route string) bool {
	if strings.HasPrefix(route, "/health/") {
		return true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	switch route {
	case "/api/admin/schema/export", "/api/admin/schema/types", "/api/admin/files/{fileId}", "/api/admin/backups/{id}":
		return false
	}
	return route == "/admin/" || strings.HasPrefix(route, "/api/admin/")
}

// requestRoute returns only a registered ServeMux template. Raw request paths
// can contain collection names, record IDs, tokens, or other private values and
// must never be copied into access logs.
func requestRoute(request *http.Request) string {
	if request == nil || request.Pattern == "" {
		return "unmatched"
	}
	pattern := request.Pattern
	if _, route, found := strings.Cut(pattern, " "); found {
		pattern = route
	}
	if pattern == "" {
		return "unmatched"
	}
	return pattern
}

// requestBodyLimitMiddleware caps every request body, not only the ones whose
// Content-Type looks like JSON. The decoder that actually reads a body accepts
// a media type through mime.ParseMediaType, which trims Unicode spaces such as
// U+00A0 that a prefix match keeps, so any Content-Type gate here can disagree
// with the decoder and let an unauthenticated request stream an unbounded body
// into memory. Every route applies its declared cap unconditionally; file uploads have a
// separate bounded streaming cap.
func requestBodyLimitMiddleware(maximumBytes int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, limitRequestBody(w, r, maximumBytes))
	})
}

type requestTooLargeKey struct{}

// limitRequestBody caps r's body at maximumBytes. The returned request carries
// a marker that records when a read reaches the cap, so writeAPIError can
// report the refusal as 413 request_too_large whichever handler-specific
// writer answers it; the dozens of JSON decoders keep their own error paths.
func limitRequestBody(w http.ResponseWriter, r *http.Request, maximumBytes int64) *http.Request {
	if r.Body == nil {
		return r
	}
	marker, ok := r.Context().Value(requestTooLargeKey{}).(*atomic.Bool)
	if !ok {
		marker = new(atomic.Bool)
		r = r.WithContext(context.WithValue(r.Context(), requestTooLargeKey{}, marker))
	}
	r.Body = &limitedRequestBody{ReadCloser: http.MaxBytesReader(w, r.Body, maximumBytes), exceeded: marker}
	return r
}

// markRequestTooLarge records that a handler refused part of the body for its
// size, such as a multipart part above its own cap.
func markRequestTooLarge(r *http.Request) {
	if marker, ok := r.Context().Value(requestTooLargeKey{}).(*atomic.Bool); ok {
		marker.Store(true)
	}
}

func requestTooLarge(r *http.Request) bool {
	marker, ok := r.Context().Value(requestTooLargeKey{}).(*atomic.Bool)
	return ok && marker.Load()
}

type limitedRequestBody struct {
	io.ReadCloser
	exceeded *atomic.Bool
}

func (b *limitedRequestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		b.exceeded.Store(true)
	}
	return n, err
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		// API errors are as sensitive and time-dependent as successful bodies.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

const corsPreflightMaxAge = "7200"

func corsMiddleware(origins []string, next http.Handler) http.Handler {
	configured := make(map[string]struct{}, len(origins))
	invalid := false
	for _, origin := range origins {
		if origin == "*" {
			invalid = true
			continue
		}
		// Both sides are compared in the form browsers serialize an Origin, so
		// a configured mixed-case host or default port still matches.
		configured[canonicalOriginString(origin)] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" || len(origins) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Origin")
		if invalid {
			writeAPIError(w, r, APIError{Status: http.StatusForbidden, Code: "cors_forbidden", Message: "Origin is not allowed"})
			return
		}
		if _, ok := configured[canonicalOriginString(origin)]; !ok {
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				writeAPIError(w, r, APIError{Status: http.StatusForbidden, Code: "cors_forbidden", Message: "Origin is not allowed"})
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			method := r.Header.Get("Access-Control-Request-Method")
			download := isManagedFileDownload(method, r.URL.Path)
			if (!download && !allowedCORSMethod(method)) || !allowedCORSHeaders(r.Header.Get("Access-Control-Request-Headers"), download) {
				writeAPIError(w, r, APIError{Status: http.StatusForbidden, Code: "cors_forbidden", Message: "Origin is not allowed"})
				return
			}
			setCORSHeaders(w, origin, download)
			methods := "GET, POST, PUT, PATCH, DELETE"
			headers := "Content-Type, Authorization, X-CSRF-Token, X-PgBase-CSRF, Idempotency-Key, If-Match, Last-Event-ID, X-PgBase-File-Size, X-PgBase-File-SHA256, PgBase-Operation-ID"
			if download {
				methods = "GET, HEAD"
				headers += ", Range"
			}
			w.Header().Set("Access-Control-Allow-Methods", methods)
			w.Header().Set("Access-Control-Allow-Headers", headers)
			// Without Max-Age a browser caches the preflight for five seconds,
			// so nearly every Bearer or JSON call would pay an extra round
			// trip. 7200 seconds is the most Chromium honors.
			w.Header().Set("Access-Control-Max-Age", corsPreflightMaxAge)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		setCORSHeaders(w, origin, isManagedFileDownload(r.Method, r.URL.Path))
		next.ServeHTTP(w, r)
	})
}

func setCORSHeaders(w http.ResponseWriter, origin string, download bool) {
	w.Header().Set("Access-Control-Allow-Origin", origin)
	exposed := "ETag, Location, Idempotency-Replayed, PgBase-Compatibility, PgBase-Operation-ID, Retry-After"
	if download {
		exposed += ", Accept-Ranges, Content-Range, Content-Disposition"
	}
	w.Header().Set("Access-Control-Expose-Headers", exposed)
}

func allowedCORSMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func allowedCORSHeaders(raw string, download bool) bool {
	if raw == "" {
		return true
	}
	for _, header := range strings.Split(raw, ",") {
		switch strings.ToLower(strings.TrimSpace(header)) {
		case "content-type", "authorization", "x-csrf-token", "x-pgbase-csrf", "idempotency-key", "if-match", "last-event-id", "x-pgbase-file-size", "x-pgbase-file-sha256",
			"pgbase-operation-id":
		case "range":
			if !download {
				return false
			}
		default:
			return false
		}
	}
	return true
}
