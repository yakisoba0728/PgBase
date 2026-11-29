package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/mailer"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

type AuthAdministration interface {
	GetAuthAdministration(context.Context, uuid.UUID) (userauth.AuthAdministration, error)
	SetAuthPolicy(context.Context, uuid.UUID, userauth.AuthPolicy) (userauth.AuthPolicy, error)
	PutOAuthProvider(context.Context, uuid.UUID, userauth.OAuthProviderConfig) (userauth.OAuthProviderConfig, error)
	DeleteOAuthProvider(context.Context, uuid.UUID, string) error
	PutMailTemplate(context.Context, uuid.UUID, userauth.MailTemplate) (userauth.MailTemplate, error)
	PreviewMailTemplate(context.Context, userauth.MailTemplate, string) (mailer.Message, error)
	PutSMTPConfig(context.Context, uuid.UUID, userauth.SMTPAdminConfig) (userauth.SMTPAdminConfig, error)
	TestSMTP(context.Context, uuid.UUID, string) error
	SetUserVerified(context.Context, uuid.UUID, bool) (userauth.ManagedUser, error)
	AdminRequestVerification(context.Context, uuid.UUID) error
	AdminRequestPasswordReset(context.Context, uuid.UUID) error
	ListOAuthIdentities(context.Context, uuid.UUID) ([]userauth.OAuthIdentitySummary, error)
	UnlinkOAuthIdentity(context.Context, uuid.UUID, string) error
	ListTokenPolicies(context.Context, uuid.UUID) ([]userauth.TokenPolicy, error)
	PutTokenPolicy(context.Context, uuid.UUID, userauth.TokenPolicy) (userauth.TokenPolicy, error)
}

type authAdministrationEndpoints struct{ service AuthAdministration }

func authAdministrationRoutes(dependencies Dependencies) []route {
	if dependencies.AuthAdministration == nil {
		return nil
	}
	e := authAdministrationEndpoints{dependencies.AuthAdministration}
	read := func(pattern string, handler http.HandlerFunc) route {
		return route{method: http.MethodGet, pattern: pattern, access: accessAdminSameOriginRead, response: atomicJSON(maximumAdminResponseBytes), deadline: deadlineDefault, handler: handler}
	}
	write := func(method, pattern string, handler http.HandlerFunc) route {
		return route{method: method, pattern: pattern, access: accessAdminSession, response: atomicJSON(maximumAdminResponseBytes), deadline: deadlineDefault, maximumRequestBytes: maximumCredentialRequestBytes, handler: handler}
	}
	return []route{
		write(http.MethodPost, "/api/admin/settings/apple/generate-client-secret", e.appleClientSecret),
		read("/api/admin/auth-collections/{id}/administration", e.get),
		write(http.MethodPut, "/api/admin/auth-collections/{id}/policy", e.policy),
		write(http.MethodPut, "/api/admin/auth-collections/{id}/oauth-providers/{provider}", e.provider),
		write(http.MethodDelete, "/api/admin/auth-collections/{id}/oauth-providers/{provider}", e.provider),
		write(http.MethodPut, "/api/admin/auth-collections/{id}/mail-templates/{purpose}", e.template),
		write(http.MethodPost, "/api/admin/auth-collections/{id}/mail-templates/{purpose}/preview", e.templatePreview),
		write(http.MethodPut, "/api/admin/auth-collections/{id}/smtp", e.smtp),
		write(http.MethodPost, "/api/admin/auth-collections/{id}/smtp/test", e.smtpTest),
		write(http.MethodPut, "/api/admin/users/{id}/verification", e.userVerification),
		write(http.MethodPost, "/api/admin/users/{id}/send-verification", e.sendVerification),
		write(http.MethodPost, "/api/admin/users/{id}/send-password-reset", e.sendReset),
		read("/api/admin/users/{id}/oauth-identities", e.userOAuthIdentities),
		write(http.MethodDelete, "/api/admin/users/{id}/oauth-identities/{provider}", e.userOAuthIdentity),
		read("/api/admin/auth-collections/{id}/token-policies", e.tokenPolicies),
		write(http.MethodPut, "/api/admin/auth-collections/{id}/token-policies/{purpose}", e.tokenPolicy),
	}
}

// appleClientSecret creates a one-time Apple OAuth client secret. The P8 is
// deliberately only held in the request and returned token; neither reaches
// collection settings, audit state, or response logs.
func (e authAdministrationEndpoints) appleClientSecret(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ClientID   string `json:"clientId"`
		TeamID     string `json:"teamId"`
		KeyID      string `json:"keyId"`
		PrivateKey string `json:"privateKey"`
		Duration   int    `json:"duration"`
	}
	if decodeStrictJSON(r, &input) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	secret, err := userauth.GenerateAppleClientSecret(userauth.AppleClientSecretInput{
		ClientID: input.ClientID, TeamID: input.TeamID, KeyID: input.KeyID, PrivateKey: input.PrivateKey, Duration: input.Duration,
	})
	if err != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Secret string `json:"secret"`
	}{secret})
}
func (e authAdministrationEndpoints) tokenPolicies(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	if err == nil {
		var v []userauth.TokenPolicy
		v, err = e.service.ListTokenPolicies(r.Context(), id)
		if err == nil {
			writeJSON(w, http.StatusOK, struct {
				Items []userauth.TokenPolicy `json:"items"`
			}{v})
			return
		}
	}
	writeAuthAdministrationError(w, r, err)
}
func (e authAdministrationEndpoints) tokenPolicy(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	var in struct {
		TTLSeconds int    `json:"ttlSeconds"`
		KeyVersion string `json:"keyVersion"`
		Key        string `json:"key"`
	}
	if err != nil || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	v, err := e.service.PutTokenPolicy(r.Context(), id, userauth.TokenPolicy{Purpose: r.PathValue("purpose"), TTLSeconds: in.TTLSeconds, KeyVersion: in.KeyVersion, Key: in.Key})
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
func (e authAdministrationEndpoints) userOAuthIdentities(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	if err == nil {
		var v []userauth.OAuthIdentitySummary
		v, err = e.service.ListOAuthIdentities(r.Context(), id)
		if err == nil {
			writeJSON(w, http.StatusOK, struct {
				Items []userauth.OAuthIdentitySummary `json:"items"`
			}{v})
			return
		}
	}
	writeAuthAdministrationError(w, r, err)
}
func (e authAdministrationEndpoints) userOAuthIdentity(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	if err == nil {
		err = e.service.UnlinkOAuthIdentity(r.Context(), id, r.PathValue("provider"))
	}
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func collectionID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, userauth.ErrValidation
	}
	return id, nil
}
func (e authAdministrationEndpoints) get(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	if err == nil {
		var v userauth.AuthAdministration
		v, err = e.service.GetAuthAdministration(r.Context(), id)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	writeAuthAdministrationError(w, r, err)
}
func (e authAdministrationEndpoints) policy(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	var in struct {
		PasswordEnabled      *bool     `json:"passwordEnabled"`
		MinimumPasswordBytes *int      `json:"minimumPasswordBytes"`
		MaximumPasswordBytes *int      `json:"maximumPasswordBytes"`
		PasswordPattern      *string   `json:"passwordPattern"`
		IdentityFields       *[]string `json:"identityFields"`
		MFAEnabled           *bool     `json:"mfaEnabled"`
		MFADurationSeconds   *int      `json:"mfaDurationSeconds"`
		MFARule              *string   `json:"mfaRule"`
		OTPEnabled           *bool     `json:"otpEnabled"`
		OTPDurationSeconds   *int      `json:"otpDurationSeconds"`
		OTPMaxAttempts       *int      `json:"otpMaxAttempts"`
	}
	tag, tagOK := ifMatchTag(r)
	if err != nil || !tagOK || decodeStrictJSON(r, &in) != nil || in.PasswordEnabled == nil || in.MinimumPasswordBytes == nil || in.MFAEnabled == nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	policy := userauth.AuthPolicy{PasswordEnabled: *in.PasswordEnabled, MinimumPasswordBytes: *in.MinimumPasswordBytes, MFAEnabled: *in.MFAEnabled, ETag: tag}
	current, getErr := e.service.GetAuthAdministration(r.Context(), id)
	if getErr != nil {
		writeAuthAdministrationError(w, r, getErr)
		return
	}
	policy.MaximumPasswordBytes, policy.PasswordPattern, policy.IdentityFields = current.Policy.MaximumPasswordBytes, current.Policy.PasswordPattern, current.Policy.IdentityFields
	policy.MFADurationSeconds, policy.MFARule = current.Policy.MFADurationSeconds, current.Policy.MFARule
	if in.MaximumPasswordBytes != nil {
		policy.MaximumPasswordBytes = *in.MaximumPasswordBytes
	}
	if in.PasswordPattern != nil {
		policy.PasswordPattern = *in.PasswordPattern
	}
	if in.IdentityFields != nil {
		policy.IdentityFields = *in.IdentityFields
	}
	if in.MFADurationSeconds != nil {
		policy.MFADurationSeconds = *in.MFADurationSeconds
	}
	if in.MFARule != nil {
		policy.MFARule = *in.MFARule
	}
	if in.OTPEnabled == nil || in.OTPDurationSeconds == nil || in.OTPMaxAttempts == nil {
		policy.OTPEnabled = current.Policy.OTPEnabled
		policy.OTPDurationSeconds = current.Policy.OTPDurationSeconds
		policy.OTPMaxAttempts = current.Policy.OTPMaxAttempts
	} else {
		policy.OTPEnabled = *in.OTPEnabled
		policy.OTPDurationSeconds = *in.OTPDurationSeconds
		policy.OTPMaxAttempts = *in.OTPMaxAttempts
	}
	v, err := e.service.SetAuthPolicy(r.Context(), id, policy)
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.Header().Set("ETag", v.ETag)
	writeJSON(w, http.StatusOK, v)
}
func (e authAdministrationEndpoints) provider(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	name := r.PathValue("provider")
	if r.Method == http.MethodDelete {
		if err == nil {
			err = e.service.DeleteOAuthProvider(r.Context(), id, name)
		}
		if err != nil {
			writeAuthAdministrationError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var in struct {
		Enabled               bool     `json:"enabled"`
		AuthorizationURL      string   `json:"authorizationUrl"`
		TokenURL              string   `json:"tokenUrl"`
		UserInfoURL           string   `json:"userInfoUrl"`
		Issuer                string   `json:"issuer"`
		JWKSURL               string   `json:"jwksUrl"`
		ClientID              string   `json:"clientId"`
		ClientSecret          string   `json:"clientSecret"`
		Scopes                []string `json:"scopes"`
		RedirectURIs          []string `json:"redirectUris"`
		SubjectField          string   `json:"subjectField"`
		EmailField            string   `json:"emailField"`
		EmailVerifiedField    string   `json:"emailVerifiedField"`
		AvatarField           string   `json:"avatarField"`
		AllowInsecureLoopback bool     `json:"allowInsecureLoopback"`
	}
	tag, tagOK := ifMatchTag(r)
	if err != nil || !tagOK || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	v, err := e.service.PutOAuthProvider(r.Context(), id, userauth.OAuthProviderConfig{ETag: tag, Name: name, Enabled: in.Enabled, AuthorizationURL: in.AuthorizationURL, TokenURL: in.TokenURL, UserInfoURL: in.UserInfoURL, Issuer: in.Issuer, JWKSURL: in.JWKSURL, ClientID: in.ClientID, ClientSecret: in.ClientSecret, Scopes: in.Scopes, RedirectURIs: in.RedirectURIs, SubjectField: in.SubjectField, EmailField: in.EmailField, EmailVerifiedField: in.EmailVerifiedField, AvatarField: in.AvatarField, AllowInsecureLoopback: in.AllowInsecureLoopback})
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.Header().Set("ETag", v.ETag)
	writeJSON(w, http.StatusOK, v)
}
func (e authAdministrationEndpoints) template(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	var in struct {
		Subject  string `json:"subject"`
		Body     string `json:"body"`
		HTMLBody string `json:"htmlBody"`
	}
	tag, tagOK := ifMatchTag(r)
	if err != nil || !tagOK || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	v, err := e.service.PutMailTemplate(r.Context(), id, userauth.MailTemplate{Purpose: r.PathValue("purpose"), Subject: in.Subject, Body: in.Body, HTMLBody: in.HTMLBody, ETag: tag})
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.Header().Set("ETag", v.ETag)
	writeJSON(w, http.StatusOK, v)
}

func (e authAdministrationEndpoints) templatePreview(w http.ResponseWriter, r *http.Request) {
	_, err := collectionID(r)
	var in struct {
		Subject   string `json:"subject"`
		Body      string `json:"body"`
		HTMLBody  string `json:"htmlBody"`
		ActionURL string `json:"actionUrl"`
	}
	if err != nil || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	v, err := e.service.PreviewMailTemplate(r.Context(), userauth.MailTemplate{Purpose: r.PathValue("purpose"), Subject: in.Subject, Body: in.Body, HTMLBody: in.HTMLBody}, in.ActionURL)
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
func (e authAdministrationEndpoints) smtp(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	var in struct {
		Address               string `json:"address"`
		From                  string `json:"from"`
		Username              string `json:"username"`
		Password              string `json:"password"`
		ServerName            string `json:"serverName"`
		ImplicitTLS           bool   `json:"implicitTls"`
		AllowInsecureLoopback bool   `json:"allowInsecureLoopback"`
	}
	tag, tagOK := ifMatchTag(r)
	if err != nil || !tagOK || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	v, err := e.service.PutSMTPConfig(r.Context(), id, userauth.SMTPAdminConfig{ETag: tag, Address: in.Address, From: in.From, Username: in.Username, Password: in.Password, ServerName: in.ServerName, ImplicitTLS: in.ImplicitTLS, AllowInsecureLoopback: in.AllowInsecureLoopback})
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.Header().Set("ETag", v.ETag)
	writeJSON(w, http.StatusOK, v)
}
func (e authAdministrationEndpoints) smtpTest(w http.ResponseWriter, r *http.Request) {
	id, err := collectionID(r)
	var in struct {
		Recipient string `json:"recipient"`
	}
	if err != nil || decodeStrictJSON(r, &in) != nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	if err = e.service.TestSMTP(r.Context(), id, in.Recipient); err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func userAdminID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, userauth.ErrValidation
	}
	return id, nil
}
func (e authAdministrationEndpoints) userVerification(w http.ResponseWriter, r *http.Request) {
	id, err := userAdminID(r)
	var in struct {
		Verified *bool `json:"verified"`
	}
	if err != nil || decodeStrictJSON(r, &in) != nil || in.Verified == nil {
		writeAuthAdministrationError(w, r, userauth.ErrValidation)
		return
	}
	u, err := e.service.SetUserVerified(r.Context(), id, *in.Verified)
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, managedUser(u))
}
func (e authAdministrationEndpoints) sendVerification(w http.ResponseWriter, r *http.Request) {
	e.userAction(w, r, e.service.AdminRequestVerification)
}
func (e authAdministrationEndpoints) sendReset(w http.ResponseWriter, r *http.Request) {
	e.userAction(w, r, e.service.AdminRequestPasswordReset)
}
func (e authAdministrationEndpoints) userAction(w http.ResponseWriter, r *http.Request, action func(context.Context, uuid.UUID) error) {
	id, err := userAdminID(r)
	if err == nil {
		err = action(r.Context(), id)
	}
	if err != nil {
		writeAuthAdministrationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ifMatchTag returns the one entity tag or "*" of an If-Match header,
// userauth.CreateOnly for If-None-Match: *, or "" when neither is sent; a list
// of tags, or both headers, are not accepted on these routes.
func ifMatchTag(r *http.Request) (string, bool) {
	set, ok := parseIfMatch(r.Header)
	if none := r.Header.Values("If-None-Match"); len(none) != 0 {
		return userauth.CreateOnly, len(none) == 1 && strings.TrimSpace(none[0]) == "*" && !set.Present
	}
	switch {
	case !ok || len(set.Values) > 1:
		return "", false
	case set.Any:
		return "*", true
	case len(set.Values) == 1:
		return set.Values[0], true
	}
	return "", true
}

func writeAuthAdministrationError(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Cache-Control", "no-store")
	response := APIError{Status: http.StatusServiceUnavailable, Code: "auth_administration_unavailable", Message: "Authentication administration is unavailable"}
	if errors.Is(err, userauth.ErrValidation) {
		response = APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Invalid authentication administration request"}
	} else if errors.Is(err, userauth.ErrNotFound) {
		response = APIError{Status: http.StatusNotFound, Code: "not_found", Message: "Authentication resource not found"}
	} else if errors.Is(err, userauth.ErrConflict) {
		response = APIError{Status: http.StatusConflict, Code: "conflict", Message: "Authentication change conflicts with current state"}
	} else if errors.Is(err, userauth.ErrPreconditionFailed) {
		response = APIError{Status: http.StatusPreconditionFailed, Code: "precondition_failed", Message: "Authentication setting has changed; reload and retry"}
	} else if errors.Is(err, userauth.ErrRateLimited) {
		w.Header().Set("Retry-After", userAuthRetryAfter(err))
		response = APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Try again later"}
	}
	response.Details = validationDetails(err)
	writeAPIError(w, r, response)
}
