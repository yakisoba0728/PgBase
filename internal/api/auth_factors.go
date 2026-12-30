package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

type AuthFactors interface {
	BeginTOTPEnrollment(context.Context, uuid.UUID, string) (userauth.TOTPEnrollment, error)
	ConfirmTOTPEnrollment(context.Context, uuid.UUID, string) (userauth.RecoveryCodes, error)
	DisableTOTP(context.Context, uuid.UUID, string, string) error
	CompleteMFA(context.Context, string, string) (userauth.Session, error)
	BeginOAuth(context.Context, string, string, string) (userauth.OAuthAuthorization, error)
	BeginOAuthWithProviderRedirect(context.Context, string, string, string, string) (userauth.OAuthAuthorization, error)
	BeginOAuthLink(context.Context, uuid.UUID, string, string, string) (userauth.OAuthAuthorization, error)
	BeginOAuthLinkWithProviderRedirect(context.Context, uuid.UUID, string, string, string, string) (userauth.OAuthAuthorization, error)
	UnlinkOAuthIdentity(context.Context, uuid.UUID, string) error
	CompleteOAuth(context.Context, string, string, string) (userauth.Session, error)
	AcceptOAuthCallback(context.Context, string, string, string, string, string) (string, error)
	RequestEmailOTP(context.Context, string, string) (userauth.EmailOTPRequest, error)
	CompleteEmailOTP(context.Context, string, string) (userauth.Session, error)
	GetOAuthAvatar(context.Context, uuid.UUID) (userauth.OAuthAvatar, error)
}

func (e userEndpoints) factorRoutes() []route {
	if e.dependencies.AuthFactors == nil {
		return nil
	}
	actions := []struct {
		name   string
		access accessPolicy
	}{
		{"totp/enroll", accessUserSession}, {"totp/confirm", accessUserSession}, {"totp/disable", accessUserSession},
		{"mfa/complete", accessPublic}, {"oauth/start", accessPublic}, {"oauth/link", accessUserSession}, {"oauth/complete", accessPublic},
		{"otp/request", accessPublic}, {"otp/complete", accessPublic},
	}
	routes := make([]route, 0, len(actions))
	for _, action := range actions {
		routes = append(routes, route{method: "POST", pattern: "/api/v1/auth/" + action.name, access: action.access, response: atomicJSON(maximumAdminResponseBytes), deadline: deadlineDefault, maximumRequestBytes: maximumCredentialRequestBytes, handler: e.factorAction(action.name)})
	}
	routes = append(routes, route{method: http.MethodGet, pattern: "/api/v1/auth/avatar", access: accessUserSession, response: passthrough(), deadline: deadlineDefault, handler: http.HandlerFunc(e.oauthAvatar)})
	routes = append(routes, route{method: http.MethodDelete, pattern: "/api/v1/auth/oauth/providers/{provider}", access: accessUserSession, response: atomicJSON(maximumAdminResponseBytes), deadline: deadlineDefault, handler: http.HandlerFunc(e.oauthUnlink)})
	routes = append(routes, route{method: http.MethodPost, pattern: "/api/v1/auth/oauth/apple/callback", access: accessPublic, response: passthrough(), deadline: deadlineDefault, maximumRequestBytes: maximumCredentialRequestBytes, handler: http.HandlerFunc(e.appleOAuthCallback)})
	return routes
}

func (e userEndpoints) oauthUnlink(w http.ResponseWriter, r *http.Request) {
	current, _ := r.Context().Value(userPrincipalKey{}).(authenticatedUser)
	if current.principal.Impersonated {
		writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
		return
	}
	if err := e.dependencies.AuthFactors.UnlinkOAuthIdentity(r.Context(), current.principal.User.ID, r.PathValue("provider")); err != nil {
		writeUserAuthError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (e userEndpoints) appleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil || len(r.PostForm) == 0 {
		http.Error(w, "invalid OAuth callback", http.StatusBadRequest)
		return
	}
	allowed := map[string]bool{"code": true, "state": true, "error": true, "error_description": true, "user": true}
	for key, values := range r.PostForm {
		if !allowed[key] || len(values) != 1 {
			http.Error(w, "invalid OAuth callback", http.StatusBadRequest)
			return
		}
	}
	destination, err := e.dependencies.AuthFactors.AcceptOAuthCallback(r.Context(), "apple", r.PostForm.Get("state"), r.PostForm.Get("code"), r.PostForm.Get("error"), r.PostForm.Get("error_description"))
	if err != nil {
		http.Error(w, "invalid OAuth callback", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (e userEndpoints) oauthAvatar(w http.ResponseWriter, r *http.Request) {
	current, _ := r.Context().Value(userPrincipalKey{}).(authenticatedUser)
	avatar, err := e.dependencies.AuthFactors.GetOAuthAvatar(r.Context(), current.principal.User.ID)
	if err != nil {
		writeUserAuthError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", avatar.MediaType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("ETag", `"`+fmt.Sprintf("%x", avatar.SHA256)+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(avatar.Content)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(avatar.Content)
}

type factorInput struct {
	CurrentPassword string          `json:"currentPassword"`
	Code            string          `json:"code"`
	ChallengeToken  string          `json:"challengeToken"`
	Provider        string          `json:"provider"`
	RedirectURI     string          `json:"redirectUri"`
	State           string          `json:"state"`
	Email           string          `json:"email"`
	OTPID           string          `json:"otpId"`
	Fields          json.RawMessage `json:"fields"`
	// CodeVerifier is returned by oauth/start or oauth/link. Requesting
	// verifier binding at start makes the verifier mandatory at completion.
	CodeVerifier        *string `json:"codeVerifier"`
	RequireCodeVerifier bool    `json:"requireCodeVerifier"`
}

func (input factorInput) validFor(action string) bool {
	if (input.Fields != nil || input.CodeVerifier != nil) && action != "oauth/complete" {
		return false
	}
	return !input.RequireCodeVerifier || action == "oauth/start" || action == "oauth/link"
}

func (e userEndpoints) factorAction(action string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		projection, ok := compileAuthProjection(w, r)
		if !ok {
			return
		}
		var input factorInput
		if decodeStrictJSON(r, &input) != nil || !input.validFor(action) {
			writeUserAuthError(w, r, userauth.ErrValidation)
			return
		}
		current, _ := r.Context().Value(userPrincipalKey{}).(authenticatedUser)
		if current.principal.Impersonated && (action == "totp/enroll" || action == "totp/confirm" || action == "totp/disable" || action == "oauth/link") {
			writeUserAuthError(w, r, userauth.ErrInvalidCredentials)
			return
		}
		result, err := e.runFactorAction(r, action, current.principal.User.ID, input)
		if err != nil {
			writeUserAuthError(w, r, err)
			return
		}
		if result == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeAuthProjectedJSON(w, http.StatusOK, projection, result)
	})
}

func (e userEndpoints) runFactorAction(r *http.Request, action string, userID uuid.UUID, input factorInput) (any, error) {
	service := e.dependencies.AuthFactors
	ctx := r.Context()
	switch action {
	case "totp/enroll":
		value, err := service.BeginTOTPEnrollment(ctx, userID, input.CurrentPassword)
		return struct {
			Secret     string `json:"secret"`
			OTPAuthURL string `json:"otpAuthUrl"`
		}{value.Secret, value.OTPAuthURL}, err
	case "totp/confirm":
		value, err := service.ConfirmTOTPEnrollment(ctx, userID, input.Code)
		return struct {
			Codes []string `json:"codes"`
		}{value.Codes}, err
	case "totp/disable":
		return nil, service.DisableTOTP(ctx, userID, input.CurrentPassword, input.Code)
	case "otp/request":
		address, ok := clientAddress(r, e.dependencies.trustedProxies())
		if !ok {
			return nil, userauth.ErrValidation
		}
		return service.RequestEmailOTP(ctx, input.Email, address)
	case "otp/complete", "mfa/complete", "oauth/complete":
		// Completing a factor records the sign-in origin for new-address alerts.
		if input.CodeVerifier != nil {
			ctx = userauth.WithOAuthCodeVerifier(ctx, *input.CodeVerifier)
		}
		address, _ := clientAddress(r, e.dependencies.trustedProxies())
		ctx = userauth.WithAuthOrigin(ctx, address)
		var session userauth.Session
		var err error
		switch action {
		case "otp/complete":
			session, err = service.CompleteEmailOTP(ctx, input.OTPID, input.Code)
		case "mfa/complete":
			session, err = service.CompleteMFA(ctx, input.ChallengeToken, input.Code)
		case "oauth/complete":
			session, err = completeOAuthWithFields(ctx, service, input.Provider, input.State, input.Code, input.Fields)
		}
		return signInSession(session), err
	case "oauth/start", "oauth/link":
		value, err := e.beginOAuth(r, action, userID, input)
		return oauthResponse(value), err
	default:
		return nil, userauth.ErrValidation
	}
}

func (e userEndpoints) beginOAuth(r *http.Request, action string, userID uuid.UUID, input factorInput) (userauth.OAuthAuthorization, error) {
	ctx := r.Context()
	if input.RequireCodeVerifier {
		ctx = userauth.WithOAuthVerifierBinding(ctx)
	}
	service := e.dependencies.AuthFactors
	bridge := e.dependencies.oauthBridge(input.Provider)
	if action == "oauth/link" {
		if bridge != "" {
			return service.BeginOAuthLinkWithProviderRedirect(ctx, userID, input.CurrentPassword, input.Provider, input.RedirectURI, bridge)
		}
		return service.BeginOAuthLink(ctx, userID, input.CurrentPassword, input.Provider, input.RedirectURI)
	}
	address, ok := clientAddress(r, e.dependencies.trustedProxies())
	if !ok {
		return userauth.OAuthAuthorization{}, userauth.ErrValidation
	}
	if bridge != "" {
		return service.BeginOAuthWithProviderRedirect(ctx, input.Provider, input.RedirectURI, bridge, address)
	}
	return service.BeginOAuth(ctx, input.Provider, input.RedirectURI, address)
}

func (d Dependencies) oauthBridge(provider string) string {
	if provider != "apple" || d.PublicURL == nil {
		return ""
	}
	return d.PublicURL.ResolveReference(&url.URL{Path: "/api/v1/auth/oauth/apple/callback"}).String()
}

func oauthResponse(value userauth.OAuthAuthorization) any {
	return struct {
		AuthorizationURL    string    `json:"authorizationUrl"`
		ExpiresAt           time.Time `json:"expiresAt"`
		State               string    `json:"state"`
		CodeVerifier        string    `json:"codeVerifier"`
		CodeChallenge       string    `json:"codeChallenge"`
		CodeChallengeMethod string    `json:"codeChallengeMethod"`
	}{value.AuthorizationURL, value.ExpiresAt, value.State, value.CodeVerifier, value.CodeChallenge, value.CodeChallengeMethod}
}
