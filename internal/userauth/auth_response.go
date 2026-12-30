package userauth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// signInResult keeps a committed authentication outcome separate from a
// transaction failure. In particular, an MFA challenge must be committed
// before the caller receives it, and a failed commit must never leak a token.
type signInResult struct {
	session Session
	authErr error
}

func (r signInResult) resolve(txErr error) (Session, error) {
	if txErr != nil {
		return Session{}, txErr
	}
	if r.authErr != nil {
		return Session{}, r.authErr
	}
	return r.session, nil
}

// issueSignInTx runs after the caller validates and consumes the first factor
// under its own row locks. Completing MFA itself bypasses this step.
func (s *Service) issueSignInTx(ctx context.Context, tx pgx.Tx, user User, now time.Time) (signInResult, error) {
	required, err := s.mfaRequiredTx(ctx, tx, user)
	if err != nil {
		return signInResult{}, err
	}
	if required {
		challenge, err := s.insertMFAChallenge(ctx, tx, user.ID, now)
		if err != nil {
			return signInResult{}, err
		}
		return signInResult{authErr: challenge}, nil
	}
	issued, err := s.insertSession(ctx, tx, user, now)
	return signInResult{session: issued}, err
}

func (s *Service) ResolveAuthCollection(ctx context.Context, nameOrID string) (AuthCollection, error) {
	value := strings.TrimSpace(nameOrID)
	if id, err := uuid.Parse(value); err == nil {
		var collection AuthCollection
		err = scanAuthCollection(s.pool.QueryRow(ctx, `select `+authCollectionColumns+` from pgbase_meta.auth_collections where id=$1`, id), &collection)
		if errors.Is(err, pgx.ErrNoRows) {
			return AuthCollection{}, ErrNotFound
		}
		return collection, err
	}
	return s.GetAuthCollection(ctx, value)
}

// IssueAuthResponseSession creates a session for an identity already verified
// by a trusted application extension. It preserves the same active, authRule,
// MFA and session-policy checks as the built-in credential flows.
func (s *Service) IssueAuthResponseSession(ctx context.Context, collectionID, userID uuid.UUID, origin string) (Session, error) {
	if err := s.ready(); err != nil || collectionID == uuid.Nil || userID == uuid.Nil || validateClientAddress(origin) != nil {
		return Session{}, ErrValidation
	}
	now, err := s.databaseNow(ctx)
	if err != nil {
		return Session{}, err
	}
	var result signInResult
	err = s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var user User
		err := scanSessionUser(tx.QueryRow(ctx, `select `+sessionUserColumns+` from pgbase_meta.users u where id=$1 and auth_collection_id=$2 and active for update`, userID, collectionID), &user)
		if errors.Is(err, pgx.ErrNoRows) {
			result.authErr = ErrInvalidCredentials
			return nil
		}
		if err != nil {
			return err
		}
		result, err = s.issueSignInTx(ctx, tx, user, now)
		return err
	})
	issued, err := result.resolve(err)
	if err != nil {
		return Session{}, err
	}
	s.trackAuthOrigin(ctx, issued.User, origin, now)
	return issued, nil
}

// GetVisibleAuthRecord is the administrator-safe record representation. It
// strips password fields and every collection field marked hidden.
func (s *Service) GetVisibleAuthRecord(ctx context.Context, collectionID, id uuid.UUID) (AuthRecord, error) {
	fields, _, err := s.authRecordRules(ctx, collectionID)
	if err != nil {
		return AuthRecord{}, err
	}
	record, err := s.GetAuthRecord(ctx, collectionID, id)
	if err != nil {
		return AuthRecord{}, err
	}
	return visibleAuthRecord(record, fields), nil
}
