//go:build integration

package adminauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/mailer"
)

func TestFailedAdministratorResetMailIsLoggedWithoutTheAddress(t *testing.T) {
	pool := newAdminAuthPool(t)
	clock := &fakeClock{now: time.Date(2026, 9, 10, 1, 2, 3, 0, time.UTC)}
	service := NewService(pool, NewArgon2idPasswords(), []byte("0123456789abcdef0123456789abcdef"), "setup-token-012345678901234567890", time.Hour, clock)
	var output bytes.Buffer
	service.ConfigureMailMonitor(mailer.NewMonitor(slog.New(slog.NewTextHandler(&output, nil)), nil))
	capture := &resetCapture{err: errors.New("535 authentication failed for admin-sentinel@example.test")}
	if err := service.ConfigurePasswordReset(capture, "https://pgbase.example", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Setup(context.Background(), "setup-token-012345678901234567890", "admin-sentinel@example.test", "correct horse battery staple", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if err := service.RequestPasswordReset(context.Background(), "unknown@example.test", "192.0.2.2"); err != nil {
		t.Fatal(err)
	}
	waitForResetMail(t, service)
	if output.Len() != 0 {
		t.Fatalf("an unknown address was logged: %s", output.String())
	}
	if err := service.RequestPasswordReset(context.Background(), "admin-sentinel@example.test", "192.0.2.3"); err != nil {
		t.Fatal(err)
	}
	waitForResetMail(t, service)
	logged := output.String()
	for _, want := range []string{"level=WARN", `msg="queued mail was not sent"`, "purpose=admin_password_reset", "stage=send", "authentication failed"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log %q does not contain %q", logged, want)
		}
	}
	if strings.Contains(logged, "admin-sentinel") || strings.Contains(logged, "reset-password#token") {
		t.Fatalf("log leaked the address or token: %s", logged)
	}
}
