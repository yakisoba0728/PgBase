//go:build integration

package userauth

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Administrator and extension password resets do not share the public
// request buckets: neither a single network bucket for every administrator
// nor the user's own forgot-password budget. The per-recipient delivery
// budget and resend cooldown still protect the mailbox.
func TestAdminPasswordResetUsesTheDeliveryBudgetNotThePublicBuckets(t *testing.T) {
	s, sender := newBudgetEmailService(t)
	ctx := t.Context()
	if err := s.ConfigureRatePolicy(RatePolicy{AccountMaxFailures: 3, NetworkMaxFailures: 2, RegistrationNetworkMaxFailures: 100, Window: 15 * time.Minute, Block: 15 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	users := make([]Session, 3)
	for index := range users {
		registered, err := s.Register(ctx, fmt.Sprintf("admin-reset-%d@example.test", index), "correct horse battery staple", fmt.Sprintf("198.51.100.%d", index+1))
		if err != nil {
			t.Fatal(err)
		}
		users[index] = registered
	}

	// More administrator resets than the public network limit allows.
	for _, user := range users {
		if err := s.AdminRequestPasswordReset(ctx, user.User.ID); err != nil {
			t.Fatalf("admin reset for %s: %v", user.User.Email, err)
		}
	}
	if sent := sender.count(t); sent != len(users) {
		t.Fatalf("reset mails sent = %d, want %d", sent, len(users))
	}

	// The user's own forgot-password budget is untouched: the two requests
	// below the account limit pass and the one reaching it is refused.
	victim := users[0].User
	for attempt := range 2 {
		if err := s.RequestPasswordReset(ctx, victim.Email, fmt.Sprintf("203.0.113.%d", attempt+1)); err != nil {
			t.Fatalf("public reset %d after an administrator reset: %v", attempt+1, err)
		}
	}
	if err := s.RequestPasswordReset(ctx, victim.Email, "203.0.113.9"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("public reset past the account limit = %v, want rate limited", err)
	}

	// The blocked public bucket does not stop an administrator either; the
	// resend cooldown does, and lifts when it expires.
	if err := s.AdminRequestPasswordReset(ctx, victim.ID); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("admin reset within the resend cooldown = %v, want rate limited", err)
	}
	expireEmailActionCooldown(t, s, victim.ID, "password_reset", victim.Email)
	if err := s.AdminRequestPasswordReset(ctx, victim.ID); err != nil {
		t.Fatalf("admin reset while the public account bucket is blocked: %v", err)
	}

	if err := s.AdminRequestPasswordReset(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admin reset for a missing user = %v, want not found", err)
	}
}
