package adminauth

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/mailer"
)

// ResetAdministratorPassword replaces an active administrator password and
// revokes all of that administrator's sessions without issuing a replacement.
func (s *Service) ResetAdministratorPassword(ctx context.Context, email, password string) (Administrator, error) {
	if err := s.ready(); err != nil {
		return Administrator{}, err
	}
	normalizedEmail, err := NormalizeEmail(email)
	if err != nil {
		return Administrator{}, err
	}
	passwordHash, err := s.passwords.Hash(password)
	if err != nil {
		return Administrator{}, err
	}
	now := s.clock.Now().UTC()
	var administrator Administrator
	err = s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, administratorLifecycleLock); err != nil {
			return err
		}
		var resetErr error
		store := NewStore(tx)
		administrator, resetErr = store.ResetAdministratorPassword(ctx, normalizedEmail, passwordHash, now)
		if resetErr != nil {
			return resetErr
		}
		emailHash := rateLimitSubjectHash(s.tokenSecret, "login", "account", normalizedEmail)
		if err := store.LockRateLimits(ctx, []int64{advisoryKey(emailHash)}); err != nil {
			return err
		}
		return store.ClearRateLimit(ctx, emailHash)
	})
	if err != nil {
		return Administrator{}, err
	}
	return administrator, nil
}

// ConfigurePasswordReset enables mail-backed administrator password recovery.
// It is startup-only configuration so request handling never retains SMTP
// credentials itself.
func (s *Service) ConfigurePasswordReset(sender mailer.Sender, baseURL string, ttl time.Duration) error {
	if s == nil || sender == nil || ttl <= 0 || ttl > maximumPasswordResetTTL {
		return ErrValidation
	}
	if !validPasswordResetURL(baseURL) {
		return ErrValidation
	}
	s.resetMailer = sender
	s.resetBaseURL = strings.TrimRight(baseURL, "/")
	s.resetTTL = ttl
	return nil
}

func validPasswordResetURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" || parsed.ForceQuery {
		return false
	}
	if strings.EqualFold(parsed.Scheme, "https") {
		return true
	}
	if !strings.EqualFold(parsed.Scheme, "http") {
		return false
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

func (s *Service) passwordResetReady() error {
	if err := s.ready(); err != nil {
		return err
	}
	if s.resetMailer == nil || s.resetBaseURL == "" || s.resetTTL <= 0 {
		return errors.New("administrator password reset is unavailable")
	}
	return nil
}

// RequestPasswordReset is intentionally indistinguishable for malformed and
// unknown addresses. It reserves account and network rate-limit capacity, then
// queues the lookup, the reset credential and the mail, so neither the
// account's existence nor mail delivery affects the response or its timing.
func (s *Service) RequestPasswordReset(ctx context.Context, email, clientAddress string) error {
	if err := s.passwordResetReady(); err != nil {
		return err
	}
	if _, err := netip.ParseAddr(clientAddress); err != nil {
		return ErrValidation
	}
	normalized, emailErr := NormalizeEmail(email)
	account := normalized
	if emailErr != nil {
		account = "<invalid>"
	}
	now := s.clock.Now().UTC()
	policy := s.currentRatePolicy()
	buckets := []rateLimitBucket{
		{hash: rateLimitSubjectHash(s.tokenSecret, "password-reset", "account", account), limit: policy.AccountMaxFailures, window: policy.Window, block: policy.Block},
		{hash: rateLimitSubjectHash(s.tokenSecret, "password-reset", "network", clientAddress), limit: policy.NetworkMaxFailures, window: policy.Window, block: policy.Block},
	}
	if err := s.admitRateLimit(ctx, buckets, now); err != nil {
		return err
	}
	if emailErr != nil {
		return nil
	}
	if !s.resetQueue.Go(ctx, func(ctx context.Context) {
		s.issuePasswordReset(ctx, normalized, now)
	}) {
		s.mailMonitor.Dropped(ctx, "admin_password_reset")
	}
	return nil
}

// WaitForQueuedMail blocks until the password reset mail queued so far is
// issued and handed to the mail server, or ctx ends.
func (s *Service) WaitForQueuedMail(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.resetQueue.Wait(ctx)
}

// issuePasswordReset runs in the reset mail queue and does nothing for an
// address without an active administrator.
func (s *Service) issuePasswordReset(ctx context.Context, normalized string, now time.Time) {
	started := time.Now()
	raw, err := GenerateToken()
	if err != nil {
		s.mailMonitor.Failed(ctx, "admin_password_reset", mailer.StageIssue, uuid.Nil, err, started)
		return
	}
	err = s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// Recheck active state after any concurrent account mutation, and keep
		// that decision serialized until the recovery credential is persisted.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, administratorLifecycleLock); err != nil {
			return err
		}
		store := NewStore(tx)
		administratorID, err := store.AdministratorID(ctx, normalized)
		if err != nil {
			return err
		}
		return store.CreatePasswordReset(ctx, hashPasswordResetToken(s.tokenSecret, raw), administratorID, now.Add(s.resetTTL))
	})
	// An address without an active administrator sends nothing and reports
	// nothing, exactly like the response the requester already received.
	if errors.Is(err, ErrInvalidCredentials) {
		return
	}
	if err != nil {
		s.mailMonitor.Failed(ctx, "admin_password_reset", mailer.StageIssue, uuid.Nil, err, started)
		return
	}
	message := mailer.Message{
		Purpose: "admin_password_reset", To: normalized, Subject: "Reset your PgBase administrator password",
		Text: s.resetBaseURL + "/admin/reset-password#token=" + url.QueryEscape(raw),
	}
	// The credential remains bounded by expiry and cleanup if delivery fails.
	if err := s.resetMailer.Send(ctx, message); err != nil {
		s.mailMonitor.Failed(ctx, "admin_password_reset", mailer.StageSend, uuid.Nil, err, started)
		return
	}
	s.mailMonitor.Sent(ctx, started)
}

// ConfigureMailMonitor reports queued password reset mail that fails or is
// dropped. Call it before serving requests.
func (s *Service) ConfigureMailMonitor(monitor *mailer.Monitor) {
	s.mailMonitor = monitor
	s.resetQueue.OnPanic(monitor.Panicked)
}

func (s *Service) ConfirmPasswordReset(ctx context.Context, rawToken, password string) error {
	if err := s.passwordResetReady(); err != nil {
		return err
	}
	decoded, decodeErr := base64.RawURLEncoding.DecodeString(rawToken)
	if decodeErr != nil || len(decoded) != tokenBytes || password == "" {
		return ErrInvalidCredentials
	}
	if err := validatePassword(password); err != nil {
		return err
	}
	tokenHash := hashPasswordResetToken(s.tokenSecret, rawToken)
	// Reject unavailable credentials before admitting expensive password work.
	// This is only a non-consuming preflight; the transaction below rechecks
	// after hashing and serializes redemption with account lifecycle changes.
	if _, err := NewStore(s.pool).PasswordResetAdministratorID(ctx, tokenHash, s.clock.Now().UTC()); err != nil {
		return err
	}
	release, err := acquireAdmission(s.passwordSlots)
	if err != nil {
		return err
	}
	passwordHash, err := s.passwords.Hash(password)
	release()
	if err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// Account management locks admins before deleting recovery credentials.
		// Enter that same lifecycle fence before locking a recovery token.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, administratorLifecycleLock); err != nil {
			return err
		}
		store := NewStore(tx)
		administratorID, err := store.ConsumePasswordReset(ctx, tokenHash, now)
		if err != nil {
			return err
		}
		_, err = store.ResetAdministratorPasswordByID(ctx, administratorID, passwordHash, now)
		return err
	})
}
