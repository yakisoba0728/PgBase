//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/testutil"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

// A sign-in through the legacy /api/v1/auth/otp/complete route records its
// origin like the password, MFA and OAuth routes, so new-origin alerts fire.
func TestLegacyEmailOTPCompletionRecordsAuthOrigin(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	service := userauth.NewService(pool, adminauth.NewArgon2idPasswords(), []byte("0123456789abcdef0123456789abcdef"), time.Hour)
	sender := &otpCodeSender{codes: map[string]string{}}
	if err := service.ConfigureEmailActions(sender, "http://localhost:8090", time.Hour); err != nil {
		t.Fatal(err)
	}
	const email = "otp-origin@example.test"
	registered, err := service.Register(ctx, email, "correct horse battery staple", "198.51.100.1")
	if err != nil {
		t.Fatal(err)
	}
	// Registration records its own origin; only the OTP sign-in is counted.
	if _, err := pool.Exec(ctx, `delete from pgbase_meta.user_auth_origins where user_id=$1`, registered.User.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pgbase_meta.auth_collection_policies set otp_enabled=true,otp_duration_seconds=300,otp_max_attempts=3 where auth_collection_id=$1`, userauth.DefaultCollectionID); err != nil {
		t.Fatal(err)
	}
	e := userEndpoints{dependencies: Dependencies{AuthFactors: service}}
	call := func(action string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/"+action, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "203.0.113.50:1000"
		w := httptest.NewRecorder()
		e.factorAction(action).ServeHTTP(w, r)
		return w
	}
	requested := call("otp/request", map[string]string{"email": email})
	if err := service.WaitForQueuedMail(ctx); err != nil {
		t.Fatal(err)
	}
	var issued struct {
		OTPID string `json:"otpId"`
	}
	if err := json.Unmarshal(requested.Body.Bytes(), &issued); err != nil || issued.OTPID == "" {
		t.Fatalf("otp/request status=%d body=%s", requested.Code, requested.Body.String())
	}
	sender.mu.Lock()
	code := sender.codes[email]
	sender.mu.Unlock()
	if completed := call("otp/complete", map[string]string{"otpId": issued.OTPID, "code": code}); completed.Code != http.StatusOK {
		t.Fatalf("otp/complete status=%d body=%s", completed.Code, completed.Body.String())
	}
	var origins int
	if err := pool.QueryRow(ctx, `select count(*) from pgbase_meta.user_auth_origins where user_id=$1`, registered.User.ID).Scan(&origins); err != nil {
		t.Fatal(err)
	}
	if origins != 1 {
		t.Fatalf("auth origins after a legacy OTP sign-in = %d, want 1", origins)
	}
}
