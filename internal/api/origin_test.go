package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCanonicalOriginMatchesTheBrowserSerialization(t *testing.T) {
	for raw, want := range map[string]string{
		"https://PgBase.Example.com:443": "https://pgbase.example.com",
		"http://127.0.0.1:80":            "http://127.0.0.1",
		"http://localhost:8090":          "http://localhost:8090",
		"https://app.example:8443":       "https://app.example:8443",
		"http://host.example:443":        "http://host.example:443",
		"https://[2001:DB8::1]:443":      "https://[2001:db8::1]",
		"https://[2001:db8::1]:8443":     "https://[2001:db8::1]:8443",
		"HTTPS://App.example.com":        "https://app.example.com",
	} {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := CanonicalOrigin(parsed).String(); got != want {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := canonicalOriginString("null"); got != "null" {
		t.Fatalf("opaque origin = %q", got)
	}
}

// A browser never sends the default port in Origin, so a public URL that
// names it must still accept the console's own mutations.
func TestAdminMutationAcceptsOriginWithoutTheConfiguredDefaultPort(t *testing.T) {
	auth := &fakeAdminAuth{setupSession: validSession()}
	handler := mustRouter(t, testDependencies(auth, mustURL("https://pgbase.example:443")))
	request := httptest.NewRequest(http.MethodPost, "/api/admin/setup",
		strings.NewReader(`{"setupToken":"secret","email":"admin@example.com","password":"correct horse battery staple"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://pgbase.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), "origin_rejected") {
		t.Fatalf("same origin rejected: %s", response.Body.String())
	}
	if auth.setupCalls != 1 {
		t.Fatalf("setup calls = %d, status=%d body=%s", auth.setupCalls, response.Code, response.Body.String())
	}
}

func TestCORSMatchesAConfiguredOriginWithMixedCaseOrDefaultPort(t *testing.T) {
	handler := mustRouter(t, Dependencies{CORSAllowedOrigins: []string{"https://App.example.com", "https://other.example:443"}})
	for _, origin := range []string{"https://app.example.com", "https://other.example"} {
		request := httptest.NewRequest(http.MethodOptions, "/health/live", nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("Access-Control-Request-Method", http.MethodGet)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("origin %s: status=%d allow origin=%q", origin, response.Code, response.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}
