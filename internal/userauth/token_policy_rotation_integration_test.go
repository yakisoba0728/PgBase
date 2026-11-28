//go:build integration

package userauth

import (
	"errors"
	"testing"
)

// Supplying a token-policy key ends the outstanding credentials of that
// purpose, also those issued in the default format before the collection had
// any policy, which no policy key version check would reject.
func TestExplicitTokenPolicyKeyInvalidatesDefaultFormatCredentials(t *testing.T) {
	s, sender := newBudgetEmailService(t)
	ctx := t.Context()
	registered, err := s.Register(ctx, "legacy-credentials@example.test", "correct horse battery staple", "legacy-credentials")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `update pgbase_meta.auth_collection_policies set otp_enabled=true,otp_duration_seconds=300,otp_max_attempts=3 where auth_collection_id=$1`, DefaultCollectionID); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPasswordReset(ctx, registered.User.Email, "legacy-reset"); err != nil {
		t.Fatal(err)
	}
	resetToken := sender.token(t)
	otp, err := s.RequestEmailOTP(ctx, registered.User.Email, "legacy-otp")
	if err != nil {
		t.Fatal(err)
	}
	otpCode := otpFromMessage(t, sender)

	// A duration-only first create generates its key and keeps the
	// default-format session valid: that is the migration path.
	if _, err := s.PutTokenPolicy(ctx, DefaultCollectionID, TokenPolicy{Purpose: "session", TTLSeconds: 120}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, registered.RawToken); err != nil {
		t.Fatalf("default-format session after a duration-only first create: %v", err)
	}
	if _, err := s.PutTokenPolicy(ctx, DefaultCollectionID, TokenPolicy{Purpose: "session", TTLSeconds: 120, KeyVersion: "after-leak", Key: "session-key-after-a-suspected-leak-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, registered.RawToken); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("default-format session after an explicit session key = %v, want invalid credentials", err)
	}
	if _, err := s.RefreshSessionForCollection(ctx, DefaultCollectionID, registered.RawToken); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("refresh of a default-format session after an explicit session key = %v, want invalid credentials", err)
	}

	for _, purpose := range []string{"password_reset", "otp"} {
		if _, err := s.PutTokenPolicy(ctx, DefaultCollectionID, TokenPolicy{Purpose: purpose, TTLSeconds: 300, KeyVersion: "after-leak-" + purpose, Key: "credential-key-after-a-suspected-leak"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ConfirmPasswordReset(ctx, resetToken, "replacement horse battery staple"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("default-format reset link after an explicit reset key = %v, want invalid credentials", err)
	}
	if _, err := s.CompleteEmailOTP(ctx, otp.OTPID, otpCode); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("default-format OTP after an explicit OTP key = %v, want invalid credentials", err)
	}

	// Credentials issued under the new keys work.
	session, err := s.Login(ctx, registered.User.Email, "correct horse battery staple", "after-leak")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, session.RawToken); err != nil {
		t.Fatalf("session issued under the new key: %v", err)
	}
	if _, err := s.PutTokenPolicy(ctx, DefaultCollectionID, TokenPolicy{Purpose: "session", TTLSeconds: 240}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, session.RawToken); err != nil {
		t.Fatalf("duration-only update revoked a session: %v", err)
	}
}
