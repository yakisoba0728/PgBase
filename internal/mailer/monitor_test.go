package mailer

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

type capturedLog struct {
	level      slog.Level
	message    string
	attributes map[string]string
}

type captureHandler struct {
	mu      sync.Mutex
	records []capturedLog
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *captureHandler) WithGroup(string) slog.Handler            { return h }
func (h *captureHandler) Handle(_ context.Context, record slog.Record) error {
	captured := capturedLog{level: record.Level, message: record.Message, attributes: map[string]string{}}
	record.Attrs(func(attribute slog.Attr) bool {
		captured.attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, captured)
	return nil
}

func (h *captureHandler) snapshot() []capturedLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]capturedLog(nil), h.records...)
}

type captureRecorder struct {
	mu     sync.Mutex
	events []observability.Event
}

func (r *captureRecorder) Record(_ context.Context, event observability.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func TestMonitorLogsFailuresWithoutAddressesOrSecrets(t *testing.T) {
	handler := &captureHandler{}
	recorder := &captureRecorder{}
	monitor := NewMonitor(slog.New(handler), recorder)
	collection := uuid.MustParse("019551d0-e9c0-7000-8000-000000000019")
	smtpErr := errors.New("550 5.1.1 <victim.sentinel@example.test>: recipient rejected; password=hunter2-sentinel")
	ctx := context.Background()

	monitor.Failed(ctx, "password_reset", StageLookup, collection,
		&StageError{Message: "send user email action", Stage: StageSend, Cause: smtpErr}, time.Now())
	monitor.Failed(ctx, "otp", StageIssue, uuid.Nil, context.DeadlineExceeded, time.Now())
	monitor.Dropped(ctx, "otp")
	monitor.Sent(ctx, time.Now())
	monitor.Panicked(ctx)

	records := handler.snapshot()
	if len(records) != 4 {
		t.Fatalf("records = %+v", records)
	}
	first := records[0]
	if first.level != slog.LevelWarn || first.message != "queued mail was not sent" ||
		first.attributes["purpose"] != "password_reset" || first.attributes["stage"] != StageSend ||
		first.attributes["auth_collection_id"] != collection.String() ||
		!strings.Contains(first.attributes["error"], "recipient rejected") {
		t.Fatalf("stage error record = %+v", first)
	}
	if _, ok := records[1].attributes["auth_collection_id"]; ok || records[1].attributes["stage"] != StageIssue {
		t.Fatalf("plain error record = %+v", records[1])
	}
	if records[2].level != slog.LevelWarn || records[2].message != "mail queue full, job dropped" || records[2].attributes["purpose"] != "otp" {
		t.Fatalf("dropped record = %+v", records[2])
	}
	if records[3].level != slog.LevelError || records[3].message != "queued mail job panicked" {
		t.Fatalf("panic record = %+v", records[3])
	}
	for _, record := range records {
		for key, value := range record.attributes {
			if strings.Contains(value, "victim.sentinel") || strings.Contains(value, "hunter2-sentinel") {
				t.Fatalf("attribute %s leaked a secret: %q", key, value)
			}
		}
	}

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var outcomes []string
	for _, event := range recorder.events {
		outcomes = append(outcomes, string(event.Operation())+"/"+string(event.Outcome()))
	}
	want := "mail_send/failure,mail_send/canceled,mail_enqueue/unavailable,mail_send/success,mail_send/failure"
	if got := strings.Join(outcomes, ","); got != want {
		t.Fatalf("recorded %s, want %s", got, want)
	}
}

func TestNilMonitorReportsNothing(t *testing.T) {
	var monitor *Monitor
	monitor.Failed(context.Background(), "otp", StageSend, uuid.Nil, errors.New("x"), time.Now())
	monitor.Dropped(context.Background(), "otp")
	monitor.Sent(context.Background(), time.Now())
	monitor.Panicked(context.Background())
	if (&StageError{Message: "opaque", Cause: errors.New("cause")}).Error() != "opaque" {
		t.Fatal("stage error exposed its cause")
	}
}

func TestRedactErrorBoundsTheLoggedText(t *testing.T) {
	if RedactError(nil) != "" {
		t.Fatal("nil error rendered text")
	}
	long := errors.New(strings.Repeat("é", maximumLoggedErrorBytes))
	if got := RedactError(long); len(got) > maximumLoggedErrorBytes || !strings.HasPrefix(got, "é") || strings.ContainsRune(got, '�') {
		t.Fatalf("redacted length=%d", len(got))
	}
}

func TestQueueReportsContainedPanics(t *testing.T) {
	queue := NewQueue(1, 1, time.Second)
	reported := make(chan struct{}, 1)
	queue.OnPanic(func(context.Context) { reported <- struct{}{} })
	if !queue.Go(context.Background(), func(context.Context) { panic("mail job") }) {
		t.Fatal("queue refused a job")
	}
	select {
	case <-reported:
	case <-time.After(5 * time.Second):
		t.Fatal("contained panic was not reported")
	}
	if err := queue.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
