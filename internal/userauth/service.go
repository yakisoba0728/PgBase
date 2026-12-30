package userauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/database"
)

const (
	minimumPasswordBytes = 12
	maximumPasswordBytes = 1024
	maximumTokenBytes    = 128
	loginNetworkLimit    = 20
	loginAccountLimit    = 5
	registerNetworkLimit = 5
)

var dummyPasswordHash = "$argon2id$v=19$m=65536,t=3,p=4$cGdiYXNlLWR1bW15LXYxIQ$AnRqzUvZayQh6Siwo8bh8R9TAt8al8dpPzH25DzI5Tk"
var dummyPassword = "pgbase dummy credential 2026"

func (s *Service) Register(ctx context.Context, email, password, clientAddress string) (Session, error) {
	return s.RegisterInCollection(ctx, DefaultCollectionID, email, password, clientAddress)
}

func (s *Service) RegisterInCollection(ctx context.Context, collectionID uuid.UUID, email, password, clientAddress string) (Session, error) {
	return s.RegisterInCollectionWithFields(ctx, collectionID, email, password, clientAddress, nil)
}

func (s *Service) RegisterWithFields(ctx context.Context, email, password, clientAddress string, fields map[string]json.RawMessage) (Session, error) {
	return s.RegisterInCollectionWithFields(ctx, DefaultCollectionID, email, password, clientAddress, fields)
}

func (s *Service) RegisterInCollectionWithFields(ctx context.Context, collectionID uuid.UUID, email, password, clientAddress string, fields map[string]json.RawMessage) (Session, error) {
	if err := s.ready(); err != nil {
		return Session{}, err
	}
	release, err := admit(s.credentialSlots)
	if err != nil {
		return Session{}, err
	}
	defer release()
	normalized, err := normalizeEmail(email)
	if err != nil {
		return Session{}, err
	}
	if err := validatePassword(password); err != nil {
		return Session{}, err
	}
	policy, err := s.authPolicy(ctx, collectionID)
	if err != nil || !passwordMatchesPolicy(password, policy) {
		return Session{}, ErrValidation
	}
	if err := validateClientAddress(clientAddress); err != nil {
		return Session{}, err
	}
	now, err := s.databaseNow(ctx)
	if err != nil {
		return Session{}, err
	}
	ratePolicy := s.currentRatePolicy()
	var registrationEnabled bool
	if err := s.pool.QueryRow(ctx, `select registration_enabled from pgbase_meta.auth_collections where id=$1`, collectionID).Scan(&registrationEnabled); errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	} else if err != nil {
		return Session{}, err
	}
	if !registrationEnabled {
		return Session{}, ErrInvalidCredentials
	}
	if collectionID == DefaultCollectionID && !s.defaultRegistration {
		return Session{}, ErrInvalidCredentials
	}
	bucket := s.subjectHash("register", "network", clientAddress)
	if err := s.consumeRateLimit(ctx, bucket, ratePolicy.RegistrationNetworkMaxFailures, now, ratePolicy.Window, ratePolicy.Block); err != nil {
		return Session{}, err
	}
	releaseHash, err := admit(s.passwordSlots)
	if err != nil {
		return Session{}, err
	}
	passwordHash, err := s.passwords.Hash(password)
	releaseHash()
	if err != nil {
		return Session{}, err
	}
	user := User{ID: uuid.New(), AuthCollectionID: collectionID, Email: normalized, CreatedAt: now}
	issued, err := s.createUserAndSession(ctx, user, passwordHash, now, fields, password)
	if database.Classify(err) == database.KindConflict {
		return Session{}, ErrConflict
	}
	if err == nil {
		s.trackAuthOrigin(ctx, user, clientAddress, now)
	}
	return issued, err
}

func (s *Service) Login(ctx context.Context, email, password, clientAddress string) (Session, error) {
	return s.LoginInCollection(ctx, DefaultCollectionID, email, password, clientAddress)
}

func (s *Service) LoginInCollection(ctx context.Context, collectionID uuid.UUID, email, password, clientAddress string) (Session, error) {
	if err := s.ready(); err != nil {
		return Session{}, err
	}
	policy, policyErr := s.authPolicy(ctx, collectionID)
	if policyErr != nil || !passwordMatchesPolicy(password, policy) {
		return Session{}, ErrInvalidCredentials
	}
	release, err := admit(s.credentialSlots)
	if err != nil {
		return Session{}, err
	}
	defer release()
	identity := strings.TrimSpace(email)
	normalizedEmail, emailErr := normalizeEmail(identity)
	accountIdentity := identity
	if emailErr == nil && slices.Contains(policy.IdentityFields, "email") {
		accountIdentity = normalizedEmail
	}
	if len(policy.IdentityFields) != 1 || policy.IdentityFields[0] != "email" {
		emailErr = nil
	}
	if err := validateClientAddress(clientAddress); err != nil {
		return Session{}, err
	}
	passwordErr := validatePassword(password)
	now, err := s.databaseNow(ctx)
	if err != nil {
		return Session{}, err
	}
	ratePolicy := s.currentRatePolicy()
	accountSubject := collectionID.String() + "\x00" + accountIdentity
	if emailErr != nil {
		// All malformed emails share one fixed-size bucket. Valid unknown emails
		// use their normalized form exactly like existing accounts, so account
		// admission does not disclose whether a user exists.
		accountSubject = collectionID.String() + "\x00<invalid>"
	}
	buckets := []rateLimitBucket{
		{hash: s.subjectHash("login", "account", accountSubject), limit: ratePolicy.AccountMaxFailures, window: ratePolicy.Window, block: ratePolicy.Block},
		{hash: s.subjectHash("login", "network", clientAddress), limit: ratePolicy.NetworkMaxFailures, window: ratePolicy.Window, block: ratePolicy.Block},
	}
	// The attempt is charged before the password is checked and refunded
	// unless it fails, so concurrent wrong passwords cannot overshoot either
	// budget.
	reservation, err := s.reserveFailures(ctx, buckets, now)
	if err != nil {
		return Session{}, err
	}
	defer reservation.refund(ctx)
	var user User
	var hash string
	lookupErr := error(ErrInvalidCredentials)
	if emailErr == nil && passwordErr == nil && identity != "" {
		user, hash, lookupErr = userByIdentityDB(ctx, s.pool, collectionID, policy.IdentityFields, identity, normalizedEmail)
		if lookupErr != nil && !errors.Is(lookupErr, ErrInvalidCredentials) {
			return Session{}, lookupErr
		}
	}
	releaseHash, err := admit(s.passwordSlots)
	if err != nil {
		return Session{}, err
	}
	shapeValid := emailErr == nil && passwordErr == nil && lookupErr == nil && user.passwordEnabled
	matches, err := s.verifyPasswordCandidate(hash, password, shapeValid)
	releaseHash()
	if err != nil {
		return Session{}, err
	}
	if !matches {
		if err := reservation.fail(); err != nil {
			return Session{}, err
		}
		return Session{}, ErrInvalidCredentials
	}
	issued, err := s.issueCheckedSession(ctx, user, hash, now, password)
	if errors.Is(err, ErrInvalidCredentials) {
		_ = reservation.fail()
	}
	if err == nil {
		s.trackAuthOrigin(ctx, user, clientAddress, now)
	}
	return issued, err
}

// userByIdentityDB permits email plus declared text profile fields.  Field names
// are read from validated policy rather than interpolated into SQL, keeping the
// JSON lookup parameterized and preventing profile-field SQL injection.
func userByIdentityDB(ctx context.Context, db database.DBTX, collectionID uuid.UUID, fields []string, identity, normalizedEmail string) (User, string, error) {
	for _, field := range fields {
		if field == "email" {
			if normalizedEmail == "" {
				continue
			}
			u, hash, err := userByEmailDB(ctx, db, collectionID, normalizedEmail, false)
			if err == nil {
				return u, hash, nil
			}
			if !errors.Is(err, ErrInvalidCredentials) {
				return User{}, "", err
			}
			continue
		}
		var u User
		var hash string
		err := scanSessionUser(db.QueryRow(ctx, `select `+sessionUserColumns+`,u.password_hash,u.password_enabled from pgbase_meta.users u join pgbase_meta.user_auth_profiles p on p.user_id=u.id where u.auth_collection_id=$1 and u.active and p.attributes ->> $2=$3`, collectionID, field, identity), &u, &hash, &u.passwordEnabled)
		if err == nil {
			u.CreatedAt = u.CreatedAt.UTC()
			return u, hash, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return User{}, "", fmt.Errorf("read user identity: %w", err)
		}
	}
	return User{}, "", ErrInvalidCredentials
}

func passwordMatchesPolicy(password string, policy AuthPolicy) bool {
	if !policy.PasswordEnabled || len(password) < policy.MinimumPasswordBytes || len(password) > policy.MaximumPasswordBytes {
		return false
	}
	if policy.PasswordPattern == "" {
		return true
	}
	re, err := regexp.Compile(policy.PasswordPattern)
	return err == nil && re.MatchString(password)
}

func (s *Service) AuthenticateForCollection(ctx context.Context, collectionID uuid.UUID, rawToken string) (Principal, error) {
	p, err := s.Authenticate(ctx, rawToken)
	if err != nil {
		return Principal{}, err
	}
	if collectionID == uuid.Nil || p.User.AuthCollectionID != collectionID {
		return Principal{}, ErrInvalidCredentials
	}
	return p, nil
}

func (s *Service) Authenticate(ctx context.Context, rawToken string) (Principal, error) {
	if err := s.ready(); err != nil {
		return Principal{}, err
	}
	release, err := admit(s.sessionSlots)
	if err != nil {
		return Principal{}, err
	}
	defer release()
	hash, err := s.sessionHash(ctx, s.pool, rawToken)
	if errors.Is(err, ErrValidation) {
		return Principal{}, ErrInvalidCredentials
	}
	if err != nil {
		return Principal{}, err
	}
	var p Principal
	var publicID *string
	// The auth identity is joined on its primary key (collection_kind,
	// collection_id, internal_id) so session authentication costs one round
	// trip; projectUserFromJoin keeps the former PublicAuth error behaviour.
	err = s.pool.QueryRow(ctx, `select u.id,u.auth_collection_id,u.email,u.email_visibility,u.verified,u.created_at,s.expires_at,s.session_kind='impersonation',coalesce(s.impersonating_admin_id,'00000000-0000-0000-0000-000000000000'),ri.external_id from pgbase_meta.user_sessions s join pgbase_meta.users u on u.id=s.user_id left join pgbase_meta.admin_sessions ads on ads.id=s.impersonating_admin_session_id left join pgbase_meta.admins a on a.id=s.impersonating_admin_id left join pgbase_meta.record_identities ri on ri.collection_kind='auth' and ri.collection_id=u.auth_collection_id and ri.internal_id=u.id where s.token_hash=$1 and s.revoked_at is null and s.expires_at>CURRENT_TIMESTAMP and u.active and (s.session_kind='user' or (ads.revoked_at is null and ads.expires_at>CURRENT_TIMESTAMP and a.active))`, hash).Scan(&p.User.ID, &p.User.AuthCollectionID, &p.User.Email, &p.User.EmailVisibility, &p.User.Verified, &p.User.CreatedAt, &p.ExpiresAt, &p.Impersonated, &p.ImpersonatingAdministratorID, &publicID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrInvalidCredentials
	}
	if err != nil {
		return Principal{}, fmt.Errorf("authenticate user session: %w", err)
	}
	p.User.CreatedAt = p.User.CreatedAt.UTC()
	p.ExpiresAt = p.ExpiresAt.UTC()
	if err := projectUserFromJoin(&p.User, publicID); err != nil {
		return Principal{}, err
	}
	return p, nil
}

func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if err := s.ready(); err != nil {
		return err
	}
	release, err := admit(s.sessionSlots)
	if err != nil {
		return err
	}
	defer release()
	hash, err := s.sessionHash(ctx, s.pool, rawToken)
	if errors.Is(err, ErrInvalidCredentials) {
		return ErrValidation
	}
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `update pgbase_meta.user_sessions set revoked_at=coalesce(revoked_at,CURRENT_TIMESTAMP) where token_hash=$1`, hash)
	if err != nil {
		return fmt.Errorf("revoke user session: %w", err)
	}
	return nil
}

func (s *Service) createUserAndSession(ctx context.Context, user User, passwordHash string, now time.Time, fields map[string]json.RawMessage, password string) (Session, error) {
	var issued Session
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if user.AuthCollectionID == uuid.Nil {
			user.AuthCollectionID = DefaultCollectionID
		}
		currentPolicy, err := lockedAuthPolicyTx(ctx, tx, user.AuthCollectionID)
		if err != nil {
			return err
		}
		if !passwordMatchesPolicy(password, currentPolicy) {
			return ErrValidation
		}

		policy, err := authRecordIDPolicy(ctx, tx, user.AuthCollectionID)
		if err != nil {
			return err
		}
		if _, err := s.recordIdentities.ReserveAuth(ctx, tx, user.AuthCollectionID, user.ID, policy, nil); err != nil {
			return fmt.Errorf("create user identity: %w", err)
		}
		_, err = tx.Exec(ctx, `insert into pgbase_meta.users(id,auth_collection_id,email,password_hash,active,created_at,updated_at) values($1,$2,$3,$4,true,$5,$5)`, user.ID, user.AuthCollectionID, user.Email, passwordHash, now)
		if err != nil {
			return fmt.Errorf("create user: %w", err)
		}
		if err := s.completePublicRegistration(ctx, tx, user, fields); err != nil {
			return err
		}
		var e error
		issued, e = s.insertSession(ctx, tx, user, now)
		return e
	})
	return issued, err
}

func (s *Service) issueCheckedSession(ctx context.Context, user User, expectedHash string, now time.Time, password string) (Session, error) {
	var result signInResult
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		collectionID := user.AuthCollectionID
		if collectionID == uuid.Nil {
			collectionID = DefaultCollectionID
		}
		policy, err := lockedAuthPolicyTx(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		if !passwordMatchesPolicy(password, policy) {
			return ErrInvalidCredentials
		}

		current, hash, err := userByEmailDB(ctx, tx, collectionID, user.Email, true)
		if err != nil {
			return err
		}
		if current.ID != user.ID || !current.passwordEnabled || !hmac.Equal([]byte(hash), []byte(expectedHash)) {
			result.authErr = ErrInvalidCredentials
			return nil
		}
		result, err = s.issueSignInTx(ctx, tx, current, now)
		return err
	})
	return result.resolve(err)
}

func (s *Service) insertSession(ctx context.Context, db database.DBTX, user User, now time.Time) (Session, error) {
	if allowed, err := s.authorizeSessionTx(ctx, db, user); err != nil {
		return Session{}, fmt.Errorf("authorize session: %w", err)
	} else if !allowed {
		return Session{}, fmt.Errorf("auth rule denied: %w", ErrInvalidCredentials)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, fmt.Errorf("generate user session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	tokenHash := s.tokenHash(token)
	ttl := s.ttl
	var configured int
	var version string
	var cipher []byte
	if err := db.QueryRow(ctx, `select ttl_seconds,key_version,key_ciphertext from pgbase_meta.auth_token_policies where auth_collection_id=$1 and purpose='session' for share`, user.AuthCollectionID).Scan(&configured, &version, &cipher); err == nil {
		ttl = time.Duration(configured) * time.Second
		key, err := s.decrypt("auth-token-policy:session", cipher)
		if err != nil {
			return Session{}, err
		}
		token = user.AuthCollectionID.String() + "." + version + "." + token
		tokenHash = keyedDigest(key, "user-session\x00", token)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Session{}, err
	}
	expires := now.Add(ttl)
	_, err := db.Exec(ctx, `insert into pgbase_meta.user_sessions(id,user_id,token_hash,expires_at,revoked_at,created_at) values($1,$2,$3,$4,null,$5)`, uuid.New(), user.ID, tokenHash, expires, now)
	if err != nil {
		return Session{}, fmt.Errorf("create user session: %w", err)
	}
	if err := s.projectUser(ctx, db, &user); err != nil {
		return Session{}, err
	}
	return Session{User: user, RawToken: token, ExpiresAt: expires}, nil
}

const sessionUserColumns = "u.id,u.auth_collection_id,u.email,u.email_visibility,u.verified,u.created_at"

func scanSessionUser(row pgx.Row, user *User, trailing ...any) error {
	return row.Scan(append([]any{&user.ID, &user.AuthCollectionID, &user.Email, &user.EmailVisibility, &user.Verified, &user.CreatedAt}, trailing...)...)
}

func userByEmailDB(ctx context.Context, db database.DBTX, collectionID uuid.UUID, email string, lock bool) (User, string, error) {
	q := `select id,auth_collection_id,email,email_visibility,verified,created_at,password_hash,password_enabled from pgbase_meta.users where auth_collection_id=$1 and email=$2 and active`
	if lock {
		q += " for update"
	}
	var u User
	var hash string
	err := scanSessionUser(db.QueryRow(ctx, q, collectionID, email), &u, &hash, &u.passwordEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, "", ErrInvalidCredentials
	}
	if err != nil {
		return User{}, "", fmt.Errorf("read user: %w", err)
	}
	u.CreatedAt = u.CreatedAt.UTC()
	return u, hash, nil
}

func (s *Service) ready() error {
	if s == nil || s.pool == nil || s.passwords == nil || len(s.secret) < 32 || s.ttl <= 0 {
		return ErrValidation
	}
	return nil
}

func (s *Service) databaseNow(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, "select CURRENT_TIMESTAMP").Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read authentication time: %w", err)
	}
	return now.UTC(), nil
}

func admit(ch chan struct{}) (func(), error) {
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	default:
		return nil, ErrRateLimited
	}
}
func (s *Service) digest(domain, value string) []byte {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(domain))
	m.Write([]byte(value))
	return m.Sum(nil)
}
func (s *Service) tokenHash(token string) []byte { return s.digest("user-session\x00", token) }
func (s *Service) subjectHash(op, axis, value string) []byte {
	return s.digest("user-rate-limit\x00"+op+"\x00"+axis+"\x00", value)
}
func normalizeEmail(email string) (string, error) {
	if len(email) > 254 || !utf8.ValidString(email) {
		return "", ErrValidation
	}
	v := strings.ToLower(strings.TrimSpace(email))
	if v == "" {
		return "", ErrValidation
	}
	for i := range len(v) {
		if v[i] >= utf8.RuneSelf {
			return "", ErrValidation
		}
	}
	a, e := mail.ParseAddress(v)
	if e != nil || a.Name != "" || a.Address != v {
		return "", ErrValidation
	}
	return v, nil
}
func validatePassword(v string) error {
	if !utf8.ValidString(v) || len(v) < minimumPasswordBytes || len(v) > maximumPasswordBytes {
		return ErrValidation
	}
	return nil
}
func validateClientAddress(v string) error {
	if v == "" || len(v) > 256 || !utf8.ValidString(v) {
		return ErrValidation
	}
	return nil
}
func validateToken(v string) error {
	if v == "" || len(v) > maximumTokenBytes {
		return ErrValidation
	}
	decoded, e := base64.RawURLEncoding.Strict().DecodeString(v)
	if e != nil || len(decoded) != 32 {
		return ErrValidation
	}
	return nil
}

// The caller holds a password slot, sometimes across a subsequent hash.
// Always run the verifier, but never accept a match on the dummy credential.
func (s *Service) verifyPasswordCandidate(hash, password string, eligible bool) (bool, error) {
	if !eligible {
		hash, password = dummyPasswordHash, dummyPassword
	}
	err := s.passwords.Verify(hash, password)
	if err != nil && !isPasswordMismatch(err) {
		return false, err
	}
	return eligible && err == nil, nil
}

// Passwords intentionally matches adminauth.Passwords so its Argon2id
// implementation can be injected. Translate that implementation's public
// mismatch sentinel while preserving unexpected verifier failures.
func isPasswordMismatch(err error) bool {
	return errors.Is(err, ErrInvalidCredentials) || errors.Is(err, adminauth.ErrInvalidCredentials)
}
