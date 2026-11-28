package mailer

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

// Failure stages reported by Monitor. They name where mail work stopped, not
// why, so they stay a small fixed set.
const (
	StageLookup   = "lookup"
	StageIssue    = "issue"
	StageTemplate = "template"
	StageSend     = "send"
	StageCleanup  = "cleanup"
)

// StageError carries the stage at which mail work failed and its cause for the
// operator log. Callers see only Message, so wrapping an error in it never
// changes what an API response or an errors.Is check observes.
type StageError struct {
	Message string
	Stage   string
	Cause   error
}

func (e *StageError) Error() string { return e.Message }

// Monitor reports mail work whose outcome no caller sees: queued password
// reset and one-time code mail, and best-effort sign-in alerts. Requests that
// cause it answer the same way whether or not mail was sent, so without this
// an SMTP outage would leave no trace anywhere. Logs carry the purpose, the
// failed stage, the auth collection and a redacted error; never an address, a
// token or a code. A nil Monitor reports nothing.
type Monitor struct {
	logger   *slog.Logger
	recorder observability.Recorder
}

// NewMonitor returns a monitor that logs to logger and records bounded
// mail_send and mail_enqueue operations to recorder. Either may be nil.
func NewMonitor(logger *slog.Logger, recorder observability.Recorder) *Monitor {
	return &Monitor{logger: logger, recorder: recorder}
}

// Sent records a message handed to the mail server.
func (m *Monitor) Sent(ctx context.Context, started time.Time) {
	if m == nil || m.recorder == nil {
		return
	}
	m.recorder.Record(ctx, observability.OperationEvent(observability.OperationMailSend, observability.OutcomeSuccess, time.Since(started)))
}

// Failed logs mail work that stopped at stage and records a failed send. When
// err is a StageError its stage and cause replace stage and err.
func (m *Monitor) Failed(ctx context.Context, purpose, stage string, authCollectionID uuid.UUID, err error, started time.Time) {
	if m == nil {
		return
	}
	var staged *StageError
	if errors.As(err, &staged) {
		stage, err = staged.Stage, staged.Cause
	}
	if m.recorder != nil {
		outcome := observability.OutcomeFailure
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			outcome = observability.OutcomeCanceled
		}
		m.recorder.Record(ctx, observability.OperationEvent(observability.OperationMailSend, outcome, time.Since(started)))
	}
	if m.logger == nil {
		return
	}
	attributes := []any{"purpose", purpose, "stage", stage, "error", RedactError(err)}
	if authCollectionID != uuid.Nil {
		attributes = append(attributes, "auth_collection_id", authCollectionID.String())
	}
	m.logger.WarnContext(ctx, "queued mail was not sent", attributes...)
}

// Dropped logs mail work the queue refused because it was full or closed.
func (m *Monitor) Dropped(ctx context.Context, purpose string) {
	if m == nil {
		return
	}
	if m.recorder != nil {
		m.recorder.Record(ctx, observability.OperationEvent(observability.OperationMailEnqueue, observability.OutcomeUnavailable, 0))
	}
	if m.logger != nil {
		m.logger.WarnContext(ctx, "mail queue full, job dropped", "purpose", purpose)
	}
}

// Panicked logs a mail job that panicked. The queue contains the panic.
func (m *Monitor) Panicked(ctx context.Context) {
	if m == nil {
		return
	}
	if m.recorder != nil {
		m.recorder.Record(ctx, observability.OperationEvent(observability.OperationMailSend, observability.OutcomeFailure, 0))
	}
	if m.logger != nil {
		m.logger.ErrorContext(ctx, "queued mail job panicked")
	}
}

var emailAddress = regexp.MustCompile(`[^\s<>"'(),;:@]+@[^\s<>"'(),;:@]+`)

const maximumLoggedErrorBytes = 512

// RedactError renders err for an operator log. Mail servers often echo the
// recipient in a rejection, so addresses are removed along with the secrets
// observability.Redact removes.
func RedactError(err error) string {
	if err == nil {
		return ""
	}
	text := observability.Redact(emailAddress.ReplaceAllString(err.Error(), "[address]"))
	if len(text) > maximumLoggedErrorBytes {
		text = strings.ToValidUTF8(text[:maximumLoggedErrorBytes], "")
	}
	return text
}
