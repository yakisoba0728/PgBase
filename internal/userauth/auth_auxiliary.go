package userauth

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

// AuthAuxiliaryQuery is the bounded administrator query contract used by the
// PocketBase compatibility adapter. Empty UUID fields are omitted filters.
type AuthAuxiliaryQuery struct {
	Kind, Provider, Fingerprint string
	CollectionID, UserID, ID    uuid.UUID
}

type AuthAuxiliaryRecord struct {
	ID          uuid.UUID  `json:"id"`
	Type        string     `json:"type"`
	Provider    string     `json:"provider,omitempty"`
	Active      *bool      `json:"active,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	ConsumedAt  *time.Time `json:"consumedAt,omitempty"`
	FirstSeenAt *time.Time `json:"firstSeenAt,omitempty"`
	LastSeenAt  *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

type authOriginContextKey struct{}

func WithAuthOrigin(ctx context.Context, address string) context.Context {
	if validateClientAddress(address) != nil {
		return ctx
	}
	return context.WithValue(ctx, authOriginContextKey{}, address)
}

func (s *Service) recordIssuedAuthOrigin(ctx context.Context, session Session, now time.Time) {
	address, _ := ctx.Value(authOriginContextKey{}).(string)
	s.trackAuthOrigin(ctx, session.User, address, now)
}

func (s *Service) trackAuthOrigin(ctx context.Context, user User, address string, now time.Time) {
	if address == "" {
		return
	}
	if added, _ := s.recordAuthOrigin(ctx, user.ID, address, now); added {
		s.sendAuthAlert(ctx, user, "New sign-in origin: "+address)
	}
}

func (s *Service) recordAuthOrigin(ctx context.Context, userID uuid.UUID, address string, now time.Time) (bool, error) {
	hash := s.subjectHash("auth-origin", "network", address)
	var added bool
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into pgbase_meta.user_auth_origins(id,user_id,fingerprint_hash,first_seen_at,last_seen_at) values($1,$2,$3,$4,$4) on conflict(user_id,fingerprint_hash) do nothing`, uuid.New(), userID, hash, now)
		if err != nil {
			return err
		}
		added = tag.RowsAffected() == 1
		if !added {
			_, err = tx.Exec(ctx, `update pgbase_meta.user_auth_origins set last_seen_at=$3 where user_id=$1 and fingerprint_hash=$2`, userID, hash, now)
		}
		return err
	})
	return added, err
}

func (s *Service) ListAuthAuxiliary(ctx context.Context, collectionID, userID uuid.UUID, kind string) ([]AuthAuxiliaryRecord, error) {
	if collectionID == uuid.Nil || userID == uuid.Nil {
		return nil, ErrValidation
	}
	if !s.authorizeManageRule(ctx, collectionID, userID, userID) {
		return nil, ErrInvalidCredentials
	}
	return s.listAuthAuxiliary(ctx, collectionID, userID, kind)
}

// AdminListAuthAuxiliary is the trusted administrator variant; callers must
// supply an authenticated administrator identity rather than a target user.
func (s *Service) AdminListAuthAuxiliary(ctx context.Context, administrator identity.Subject, collectionID, userID uuid.UUID, kind string) ([]AuthAuxiliaryRecord, error) {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil || collectionID == uuid.Nil || userID == uuid.Nil {
		return nil, ErrValidation
	}
	if _, err := s.GetAuthRecord(ctx, collectionID, userID); err != nil {
		return nil, err
	}
	return s.listAuthAuxiliary(ctx, collectionID, userID, kind)
}

func (s *Service) listAuthAuxiliary(ctx context.Context, collectionID, userID uuid.UUID, kind string) ([]AuthAuxiliaryRecord, error) {
	// A scoped list must never omit either predicate.
	if collectionID == uuid.Nil || userID == uuid.Nil {
		return nil, ErrValidation
	}
	query, args, err := s.authAuxiliarySQL(AuthAuxiliaryQuery{Kind: kind, CollectionID: collectionID, UserID: userID})
	if err != nil {
		return nil, err
	}
	switch kind {
	case "otps":
		query += " order by x.created_at desc limit 100"
	case "authOrigins":
		query += " order by x.last_seen_at desc"
	}
	return s.queryAuthAuxiliary(ctx, query, args...)
}

func (s *Service) DeleteAuthAuxiliary(ctx context.Context, collectionID, userID uuid.UUID, kind string, id uuid.UUID) error {
	if collectionID == uuid.Nil || userID == uuid.Nil || id == uuid.Nil {
		return ErrValidation
	}
	if !s.authorizeManageRule(ctx, collectionID, userID, userID) {
		return ErrInvalidCredentials
	}
	return s.deleteAuthAuxiliary(ctx, collectionID, userID, kind, id)
}
func (s *Service) AdminDeleteAuthAuxiliary(ctx context.Context, administrator identity.Subject, collectionID, userID uuid.UUID, kind string, id uuid.UUID) error {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil || collectionID == uuid.Nil || userID == uuid.Nil || id == uuid.Nil {
		return ErrValidation
	}
	if _, err := s.GetAuthRecord(ctx, collectionID, userID); err != nil {
		return err
	}
	return s.deleteAuthAuxiliary(ctx, collectionID, userID, kind, id)
}

// AdminQueryAuthAuxiliary implements the exact collection/record/id helpers
// without exposing credential material or accepting raw SQL.
func (s *Service) AdminQueryAuthAuxiliary(ctx context.Context, administrator identity.Subject, q AuthAuxiliaryQuery) ([]AuthAuxiliaryRecord, error) {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil {
		return nil, ErrValidation
	}
	query, args, err := s.authAuxiliarySQL(q)
	if err != nil {
		return nil, err
	}
	return s.queryAuthAuxiliary(ctx, query+" order by 9 desc limit 1000", args...)
}

// Each source projects exactly the public auxiliary fields in scan order.
// Factors and origins belong to a collection through the owning user.
func (s *Service) authAuxiliarySQL(q AuthAuxiliaryQuery) (string, []any, error) {
	var query string
	collection := "x.auth_collection_id"
	switch q.Kind {
	case "externalAuths":
		query = `select x.id,'externalAuth',x.provider,null::boolean,null::timestamptz,null::timestamptz,null::timestamptz,null::timestamptz,x.created_at
			from pgbase_meta.user_oauth_identities x`
	case "mfas":
		query = `select x.id,'mfa','',x.active,null::timestamptz,null::timestamptz,null::timestamptz,null::timestamptz,x.created_at
			from pgbase_meta.user_totp_factors x join pgbase_meta.users u on u.id=x.user_id`
		collection = "u.auth_collection_id"
	case "otps":
		query = `select x.id,'otp','',null::boolean,x.expires_at,x.consumed_at,null::timestamptz,null::timestamptz,x.created_at
			from pgbase_meta.user_email_otps x`
	case "authOrigins":
		query = `select x.id,'authOrigin','',null::boolean,null::timestamptz,null::timestamptz,x.first_seen_at,x.last_seen_at,x.first_seen_at
			from pgbase_meta.user_auth_origins x join pgbase_meta.users u on u.id=x.user_id`
		collection = "u.auth_collection_id"
	default:
		return "", nil, ErrValidation
	}
	var args []any
	var where []string
	add := func(column string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf("%s=$%d", column, len(args)))
	}
	if q.CollectionID != uuid.Nil {
		add(collection, q.CollectionID)
	}
	if q.UserID != uuid.Nil {
		add("x.user_id", q.UserID)
	}
	if q.ID != uuid.Nil {
		add("x.id", q.ID)
	}
	if q.Kind == "externalAuths" && q.Provider != "" {
		add("x.provider", q.Provider)
	}
	if q.Kind == "authOrigins" && q.Fingerprint != "" {
		add("x.fingerprint_hash", s.subjectHash("auth-origin", "network", q.Fingerprint))
	}
	if len(where) != 0 {
		query += " where " + strings.Join(where, " and ")
	}
	return query, args, nil
}

func (s *Service) queryAuthAuxiliary(ctx context.Context, query string, args ...any) ([]AuthAuxiliaryRecord, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AuthAuxiliaryRecord{}
	for rows.Next() {
		var v AuthAuxiliaryRecord
		if err := rows.Scan(&v.ID, &v.Type, &v.Provider, &v.Active, &v.ExpiresAt, &v.ConsumedAt, &v.FirstSeenAt, &v.LastSeenAt, &v.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// AdminDeleteAuthAuxiliaryScope atomically deletes a whole record scope or
// expired global scope. External-auth deletion retains the native last-login guard.
func (s *Service) AdminDeleteAuthAuxiliaryScope(ctx context.Context, administrator identity.Subject, q AuthAuxiliaryQuery, expired bool) error {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil {
		return ErrValidation
	}
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		switch q.Kind {
		case "externalAuths":
			if q.CollectionID == uuid.Nil || q.UserID == uuid.Nil || expired {
				return ErrValidation
			}
			actual, canSignIn, err := s.lockOAuthRemovalUser(ctx, tx, q.CollectionID, q.UserID)
			if err != nil {
				return err
			}
			var count int
			if err = tx.QueryRow(ctx, `select count(*) from pgbase_meta.user_oauth_identities where auth_collection_id=$1 and user_id=$2`, actual, q.UserID).Scan(&count); err != nil {
				return err
			}
			if count > 0 && !canSignIn {
				return ErrValidation
			}
			_, err = tx.Exec(ctx, `delete from pgbase_meta.user_oauth_identities where auth_collection_id=$1 and user_id=$2`, actual, q.UserID)
			return err
		case "mfas":
			if expired {
				_, err = tx.Exec(ctx, `delete from pgbase_meta.user_mfa_challenges where expires_at<=CURRENT_TIMESTAMP or consumed_at is not null`)
			} else {
				_, err = tx.Exec(ctx, `delete from pgbase_meta.user_totp_factors f using pgbase_meta.users u where f.user_id=u.id and u.auth_collection_id=$1 and f.user_id=$2`, q.CollectionID, q.UserID)
			}
		case "otps":
			if expired {
				_, err = tx.Exec(ctx, `delete from pgbase_meta.user_email_otps where expires_at<=CURRENT_TIMESTAMP or consumed_at is not null`)
			} else {
				_, err = tx.Exec(ctx, `delete from pgbase_meta.user_email_otps where auth_collection_id=$1 and user_id=$2`, q.CollectionID, q.UserID)
			}
		case "authOrigins":
			if expired {
				return ErrValidation
			}
			_, err = tx.Exec(ctx, `delete from pgbase_meta.user_auth_origins o using pgbase_meta.users u where o.user_id=u.id and u.auth_collection_id=$1 and o.user_id=$2`, q.CollectionID, q.UserID)
		default:
			return ErrValidation
		}
		return err
	})
}

func (s *Service) AdminFindAuthRecordByToken(ctx context.Context, administrator identity.Subject, token string, validTypes []string) (AuthRecord, error) {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil || token == "" {
		return AuthRecord{}, ErrValidation
	}
	allowed := len(validTypes) == 0
	for _, v := range validTypes {
		if v == "auth" {
			allowed = true
		}
	}
	if allowed {
		p, err := s.Authenticate(ctx, token)
		if err == nil {
			return s.GetAuthRecord(ctx, p.User.AuthCollectionID, p.User.ID)
		}
	}
	typePurpose := map[string]string{"verifyEmail": "verify", "changeEmail": "email_change", "passwordReset": "password_reset"}
	for publicType, purpose := range typePurpose {
		accept := len(validTypes) == 0
		for _, v := range validTypes {
			if v == publicType {
				accept = true
			}
		}
		if !accept {
			continue
		}
		hash := s.actionTokenHash(purpose, token)
		if version, _, ok := splitPolicyToken(token); ok {
			var cipher []byte
			if err := s.pool.QueryRow(ctx, `select key_ciphertext from pgbase_meta.auth_token_policies where key_version=$1 and purpose=$2`, version, purpose).Scan(&cipher); err != nil {
				continue
			}
			key, err := s.decrypt("auth-token-policy:"+purpose, cipher)
			if err != nil {
				continue
			}
			hash = keyedDigest(key, "user-email-action\x00"+purpose+"\x00", token)
		}
		var id, collection uuid.UUID
		var credential []byte
		var encoded, email string
		err := s.pool.QueryRow(ctx, `select u.id,u.auth_collection_id,a.credential_hash,u.password_hash,u.email from pgbase_meta.user_email_actions a join pgbase_meta.users u on u.id=a.user_id where a.token_hash=$1 and a.purpose=$2 and a.consumed_at is null and a.expires_at>CURRENT_TIMESTAMP and u.active`, hash, purpose).Scan(&id, &collection, &credential, &encoded, &email)
		if err == nil && hmac.Equal(credential, s.emailActionCredentialHash(purpose, encoded, email)) {
			return s.GetAuthRecord(ctx, collection, id)
		}
	}
	return AuthRecord{}, ErrInvalidCredentials
}

func (s *Service) AdminFindAuthRecordByEmail(ctx context.Context, administrator identity.Subject, collectionID uuid.UUID, email string) (AuthRecord, error) {
	if administrator.Kind != identity.Administrator || administrator.ID == uuid.Nil || collectionID == uuid.Nil {
		return AuthRecord{}, ErrValidation
	}
	email, err := normalizeEmail(email)
	if err != nil {
		return AuthRecord{}, err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `select id from pgbase_meta.users where auth_collection_id=$1 and email=$2`, collectionID, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthRecord{}, ErrNotFound
	}
	if err != nil {
		return AuthRecord{}, err
	}
	return s.GetAuthRecord(ctx, collectionID, id)
}
func (s *Service) deleteAuthAuxiliary(ctx context.Context, collectionID, userID uuid.UUID, kind string, id uuid.UUID) error {
	var tag pgconn.CommandTag
	var err error
	switch kind {
	case "externalAuths":
		return s.unlinkOAuthIdentityByID(ctx, collectionID, userID, id)
	case "mfas":
		tag, err = s.pool.Exec(ctx, `delete from pgbase_meta.user_totp_factors where user_id=$1 and id=$2`, userID, id)
	case "otps":
		tag, err = s.pool.Exec(ctx, `delete from pgbase_meta.user_email_otps where auth_collection_id=$1 and user_id=$2 and id=$3`, collectionID, userID, id)
	case "authOrigins":
		tag, err = s.pool.Exec(ctx, `delete from pgbase_meta.user_auth_origins where user_id=$1 and id=$2`, userID, id)
	default:
		return ErrValidation
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) authorizeManageRule(ctx context.Context, collectionID, actorID, targetID uuid.UUID) bool {
	fields, rules, err := s.authRecordRules(ctx, collectionID)
	if err != nil {
		return false
	}
	record, err := s.GetAuthRecord(ctx, collectionID, targetID)
	if err != nil {
		return false
	}
	return s.authorizeManagedAuthRecord(ctx, collectionID, actorID, record, fields, rules.Manage, nil)
}
