package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

type UserAuth interface {
	Register(context.Context, string, string, string) (userauth.Session, error)
	Login(context.Context, string, string, string) (userauth.Session, error)
	Authenticate(context.Context, string) (userauth.Principal, error)
	Logout(context.Context, string) error
	ListUsers(context.Context, userauth.UserQuery) (userauth.UserPage, error)
	SetUserActive(context.Context, uuid.UUID, bool) (userauth.ManagedUser, error)
	RevokeUserSessions(context.Context, uuid.UUID) (int64, error)
	ChangePassword(context.Context, uuid.UUID, string, string) error
}

type UserImpersonator interface {
	Impersonate(context.Context, uuid.UUID, string, time.Duration) (userauth.Session, error)
}

type RecordAccess interface {
	Get(context.Context, string) (recordaccess.Policy, error)
	Set(context.Context, string, bool) (recordaccess.Policy, error)
}

type userPrincipalKey struct{}
type authenticatedUser struct {
	principal userauth.Principal
	token     string
}

func userSessionMiddleware(auth UserAuth, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		values := r.Header.Values("Authorization")
		if len(values) != 1 || len(values[0]) > 256 {
			writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
			return
		}
		parts := strings.Fields(values[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
			return
		}
		if auth == nil {
			writeUserAuthError(w, r, errors.New("user authentication unavailable"))
			return
		}
		principal, err := auth.Authenticate(r.Context(), parts[1])
		if err != nil {
			writeUserAuthError(w, r, err)
			return
		}
		if !(identity.Subject{Kind: identity.User, ID: principal.User.ID}).Valid() {
			writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
			return
		}
		if metadata, ok := r.Context().Value(requestLogContextKey{}).(*requestLogContext); ok && metadata.includeAuth {
			metadata.authKind, metadata.authID = "user", principal.User.ID.String()
		}
		ctx := context.WithValue(r.Context(), userPrincipalKey{}, authenticatedUser{principal: principal, token: parts[1]})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type userEndpoints struct{ dependencies Dependencies }

func (e userEndpoints) credentials(register bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		projection, ok := compileAuthProjection(w, r)
		if !ok {
			return
		}
		if register && !e.dependencies.UserRegistrationEnabled {
			writeAPIError(w, r, APIError{Status: http.StatusForbidden, Code: "registration_disabled", Message: "User registration is disabled"})
			return
		}
		var input struct {
			Email    string          `json:"email"`
			Password string          `json:"password"`
			Fields   json.RawMessage `json:"fields"`
		}
		if err := decodeStrictJSON(r, &input); err != nil || !register && input.Fields != nil {
			writeUserAuthError(w, r, userauth.ErrValidation)
			return
		}
		address, ok := clientAddress(r, e.dependencies.trustedProxies())
		if !ok {
			writeUserAuthError(w, r, userauth.ErrValidation)
			return
		}
		auth := e.dependencies.UserAuth
		if auth == nil {
			writeUserAuthError(w, r, errors.New("user authentication unavailable"))
			return
		}
		var session userauth.Session
		var err error
		status := http.StatusOK
		if register {
			session, err = registerWithFields(r.Context(), auth, input.Email, input.Password, address, input.Fields)
			status = http.StatusCreated
		} else {
			session, err = auth.Login(r.Context(), input.Email, input.Password, address)
		}
		if err != nil {
			writeUserAuthError(w, r, err)
			return
		}
		writeAuthProjectedJSON(w, status, projection, userSessionResponse{Token: session.RawToken, User: publicUser(session.User), ExpiresAt: session.ExpiresAt})
	})
}

type userResponse struct {
	Verified        bool      `json:"verified"`
	ID              string    `json:"id"`
	Email           string    `json:"email"`
	EmailVisibility bool      `json:"emailVisibility"`
	CreatedAt       time.Time `json:"createdAt"`
}

func publicUser(user userauth.User) userResponse {
	id := user.PublicID
	if id == "" {
		id = user.ID.String()
	}
	return userResponse{ID: id, Email: user.Email, EmailVisibility: user.EmailVisibility, Verified: user.Verified, CreatedAt: user.CreatedAt}
}

type userSessionResponse struct {
	Token                        string       `json:"token,omitempty"`
	User                         userResponse `json:"user"`
	ExpiresAt                    time.Time    `json:"expiresAt"`
	Impersonated                 bool         `json:"impersonated,omitempty"`
	ImpersonatingAdministratorID string       `json:"impersonatingAdministratorId,omitempty"`
}

func userSessionFromResult(session userauth.Session) userSessionResponse {
	actor := ""
	if session.ImpersonatingAdministratorID != uuid.Nil {
		actor = session.ImpersonatingAdministratorID.String()
	}
	return userSessionResponse{Token: session.RawToken, User: publicUser(session.User), ExpiresAt: session.ExpiresAt, Impersonated: session.Impersonated, ImpersonatingAdministratorID: actor}
}

func userSessionFromPrincipal(principal userauth.Principal) userSessionResponse {
	return userSessionFromResult(userauth.Session{User: principal.User, ExpiresAt: principal.ExpiresAt, Impersonated: principal.Impersonated, ImpersonatingAdministratorID: principal.ImpersonatingAdministratorID})
}

func (e userEndpoints) session(w http.ResponseWriter, r *http.Request) {
	projection, ok := compileAuthProjection(w, r)
	if !ok {
		return
	}
	current, ok := r.Context().Value(userPrincipalKey{}).(authenticatedUser)
	if !ok {
		writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
		return
	}
	writeAuthProjectedJSON(w, http.StatusOK, projection, userSessionFromPrincipal(current.principal))
}

func (e userEndpoints) logout(w http.ResponseWriter, r *http.Request) {
	current, ok := r.Context().Value(userPrincipalKey{}).(authenticatedUser)
	if !ok {
		writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
		return
	}
	if err := e.dependencies.UserAuth.Logout(r.Context(), current.token); err != nil {
		writeUserAuthError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e userEndpoints) access(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	service := e.dependencies.RecordAccess
	if service == nil {
		writeRecordError(w, r, errors.New("record access service unavailable"))
		return
	}
	var policy recordaccess.Policy
	var err error
	if r.Method == http.MethodPut {
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if decodeStrictJSON(r, &input) != nil || input.Enabled == nil {
			writeInvalidRecordRequest(w, r)
			return
		}
		policy, err = service.Set(r.Context(), r.PathValue("collection"), *input.Enabled)
	} else {
		policy, err = service.Get(r.Context(), r.PathValue("collection"))
	}
	if err != nil {
		writeRecordError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Collection string `json:"collection"`
		Enabled    bool   `json:"enabled"`
	}{policy.Collection, policy.Enabled})
}

func writeUserAuthError(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Cache-Control", "no-store")
	var challenge *userauth.MFARequiredError
	if errors.As(err, &challenge) {
		writeAPIError(w, r, APIError{Status: http.StatusUnauthorized, Code: "mfa_required", Message: "Additional authentication is required", Details: map[string][]string{"challengeToken": {challenge.ChallengeToken}, "expiresAt": {challenge.ExpiresAt.Format(time.RFC3339)}}})
		return
	}
	response := APIError{Status: http.StatusServiceUnavailable, Code: "authentication_unavailable", Message: "Authentication is unavailable"}
	switch {
	case errors.Is(err, userauth.ErrValidation):
		response = APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Invalid authentication request"}
	case errors.Is(err, userauth.ErrInvalidCredentials):
		w.Header().Set("WWW-Authenticate", "Bearer")
		response = APIError{Status: http.StatusUnauthorized, Code: "invalid_credentials", Message: "Invalid credentials"}
	case errors.Is(err, userauth.ErrConflict):
		response = APIError{Status: http.StatusConflict, Code: "user_conflict", Message: "User cannot be registered"}
	case errors.Is(err, userauth.ErrRateLimited):
		w.Header().Set("Retry-After", userAuthRetryAfter(err))
		response = APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Try again later"}
	}
	writeAPIError(w, r, response)
}

// userAuthRetryAfter is the Retry-After value, in whole seconds, for a
// userauth rate-limit refusal.
func userAuthRetryAfter(err error) string {
	var limited *userauth.RateLimitedError
	if errors.As(err, &limited) && limited.RetryAfter > 0 {
		return strconv.FormatInt(int64(math.Ceil(limited.RetryAfter.Seconds())), 10)
	}
	return "60"
}
