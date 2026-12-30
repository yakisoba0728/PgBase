package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestSessionBearerTokenParsing(t *testing.T) {
	maxToken := strings.Repeat("a", 256-len("Bearer "))
	for _, tc := range []struct {
		name    string
		headers []string
		want    string
	}{
		{"mixed case", []string{" bEaReR\tabc "}, "abc"},
		{"header at limit", []string{"Bearer " + maxToken}, maxToken},
		{"header over limit", []string{"Bearer " + maxToken + "a"}, ""},
		{"missing", nil, ""},
		{"multiple headers", []string{"Bearer abc", "Bearer abc"}, ""},
		{"missing token", []string{"Bearer"}, ""},
		{"multiple values", []string{"Bearer abc def"}, ""},
		{"other scheme", []string{"Basic abc"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, ok := sessionBearerToken(http.Header{"Authorization": tc.headers})
			if token != tc.want || ok != (tc.want != "") {
				t.Fatalf("unexpected bearer parsing result, ok = %v", ok)
			}
		})
	}
}

func TestFactorInputScopesOAuthFields(t *testing.T) {
	verifier := "verifier"
	for _, action := range []string{"oauth/start", "oauth/link", "oauth/complete", "otp/request", "otp/complete", "mfa/complete", "totp/enroll", "totp/confirm", "totp/disable"} {
		t.Run(action, func(t *testing.T) {
			if !(factorInput{}).validFor(action) {
				t.Fatal("ordinary payload refused")
			}
			for _, input := range []factorInput{{CodeVerifier: &verifier}, {Fields: []byte("{}")}} {
				if input.validFor(action) != (action == "oauth/complete") {
					t.Fatal("OAuth completion attribute accepted on the wrong action")
				}
			}
			if (factorInput{RequireCodeVerifier: true}).validFor(action) != (action == "oauth/start" || action == "oauth/link") {
				t.Fatal("OAuth binding flag accepted on the wrong action")
			}
		})
	}
}
