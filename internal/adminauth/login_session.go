package adminauth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// admitLogin runs after the caller has locked and verified the administrator.
// A refusal may need to be counted and committed by the caller. A transaction
// error always rolls back, including failure to consume the accepted counter.
func (s *Service) admitLogin(ctx context.Context, store *Store, id uuid.UUID, address, otp string, now func() time.Time) (refusal *Error, txErr error) {
	ciphertext, lastCounter, enabled, err := store.TOTPForUpdate(ctx, id)
	if err != nil {
		return nil, err
	}
	var counter int64
	if enabled {
		if otp == "" {
			return ErrOTPRequired, nil
		}
		secret, decryptErr := s.decryptTOTP(ciphertext)
		minimum := int64(-1)
		if lastCounter != nil {
			minimum = *lastCounter
		}
		var valid bool
		counter, valid = matchTOTP(secret, otp, now(), minimum)
		if decryptErr != nil || !valid {
			return ErrInvalidCredentials, nil
		}
	}
	if err := authorizeIP(ctx, store, id, address); err != nil {
		if errors.Is(err, ErrIPRestricted) {
			return ErrInvalidCredentials, nil
		}
		return nil, err
	}
	if enabled {
		return nil, store.ConsumeTOTP(ctx, id, counter)
	}
	return nil, nil
}

// Session insertion, factor consumption and successful limiter cleanup share
// one transaction. Return the issued material only after that transaction commits.
func (s *Service) issueLoginSession(ctx context.Context, store *Store, administrator Administrator, now time.Time) (Session, error) {
	raw, err := GenerateToken()
	if err != nil {
		return Session{}, err
	}
	expiresAt := now.Add(s.sessionTTL)
	if err := store.CreateSession(ctx, uuid.New(), administrator.ID, HashSessionToken(s.tokenSecret, raw), expiresAt, now); err != nil {
		return Session{}, err
	}
	return Session{Administrator: administrator, RawToken: raw, ExpiresAt: expiresAt, CSRFToken: DeriveCSRFToken(s.tokenSecret, raw)}, nil
}
