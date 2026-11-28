//go:build integration

package userauth

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/mailer"
)

type mailLogHandler struct {
	mu      sync.Mutex
	records []map[string]string
}

func (h *mailLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *mailLogHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *mailLogHandler) WithGroup(string) slog.Handler            { return h }
func (h *mailLogHandler) Handle(_ context.Context, record slog.Record) error {
	attributes := map[string]string{"message": record.Message, "level": record.Level.String()}
	record.Attrs(func(attribute slog.Attr) bool {
		attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, attributes)
	return nil
}

func (h *mailLogHandler) snapshot() []map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]string(nil), h.records...)
}

// rejectingSender stands for a mail server that refuses every message and,
// like many real ones, echoes the recipient in its answer.
type rejectingSender struct{}

func (rejectingSender) Send(_ context.Context, message mailer.Message) error {
	return errors.New("550 5.7.1 <" + message.To + "> sender domain rejected")
}

func TestQueuedMailFailuresAreLoggedWithoutAddresses(t *testing.T) {
	ctx := context.Background()
	handler := &mailLogHandler{}
	service := NewService(newUserAuthPool(t), adminauth.NewArgon2idPasswords(), []byte("0123456789abcdef0123456789abcdef"), time.Hour)
	service.ConfigureMailMonitor(mailer.NewMonitor(slog.New(handler), nil))
	if err := service.ConfigureEmailActions(rejectingSender{}, "http://localhost:8090", time.Hour); err != nil {
		t.Fatal(err)
	}
	registered, err := service.Register(ctx, "monitored-mail@example.test", "correct horse battery staple", "monitored-mail-register")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.pool.Exec(ctx, `update pgbase_meta.auth_collection_policies set otp_enabled=true where auth_collection_id=$1`, DefaultCollectionID); err != nil {
		t.Fatal(err)
	}
	// An unknown address is silent in the log too: only a real account's
	// failed delivery is an operator problem.
	if err := service.RequestPasswordReset(ctx, "unknown-monitored@example.test", "monitored-mail-unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestEmailOTP(ctx, "unknown-monitored@example.test", "monitored-mail-unknown-otp"); err != nil {
		t.Fatal(err)
	}
	if err := service.RequestPasswordReset(ctx, registered.User.Email, "monitored-mail-reset"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestEmailOTP(ctx, registered.User.Email, "monitored-mail-otp"); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := service.WaitForQueuedMail(waitCtx); err != nil {
		t.Fatal(err)
	}
	purposes := map[string]bool{}
	for _, record := range handler.snapshot() {
		for key, value := range record {
			if strings.Contains(value, "monitored") || strings.Contains(value, "@example.test") {
				t.Fatalf("log attribute %s leaked an address: %q", key, value)
			}
		}
		if record["message"] != "queued mail was not sent" || record["level"] != "WARN" ||
			record["stage"] != mailer.StageSend || record["auth_collection_id"] != DefaultCollectionID.String() ||
			!strings.Contains(record["error"], "sender domain rejected") {
			t.Fatalf("unexpected log record %+v", record)
		}
		purposes[record["purpose"]] = true
	}
	if len(handler.snapshot()) != 2 || !purposes["password_reset"] || !purposes["otp"] {
		t.Fatalf("failure records = %+v", handler.snapshot())
	}
}

func TestDroppedQueuedMailIsLogged(t *testing.T) {
	ctx := context.Background()
	handler := &mailLogHandler{}
	sender := &stalledSender{entered: make(chan string, 4), release: make(chan struct{})}
	service := NewService(newUserAuthPool(t), adminauth.NewArgon2idPasswords(), []byte("0123456789abcdef0123456789abcdef"), time.Hour)
	service.mailQueue = mailer.NewQueue(1, 1, time.Minute)
	service.ConfigureMailMonitor(mailer.NewMonitor(slog.New(handler), nil))
	if err := service.ConfigureEmailActions(sender, "http://localhost:8090", time.Hour); err != nil {
		t.Fatal(err)
	}
	registered, err := service.Register(ctx, "dropped-mail@example.test", "correct horse battery staple", "dropped-mail-register")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RequestPasswordReset(ctx, registered.User.Email, "dropped-mail-first"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sender.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first reset never reached the mail server")
	}
	// The one-slot queue is busy, so this request is refused, and the
	// requester still gets the same answer.
	if err := service.RequestPasswordReset(ctx, registered.User.Email, "dropped-mail-second"); err != nil {
		t.Fatal(err)
	}
	close(sender.release)
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := service.WaitForQueuedMail(waitCtx); err != nil {
		t.Fatal(err)
	}
	records := handler.snapshot()
	if len(records) != 1 || records[0]["message"] != "mail queue full, job dropped" || records[0]["purpose"] != "password_reset" {
		t.Fatalf("dropped mail records = %+v", records)
	}
}
