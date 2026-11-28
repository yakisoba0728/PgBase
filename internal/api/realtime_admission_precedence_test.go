package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

type realtimeAdmissionProbe struct {
	called  bool
	subject identity.Subject
}

func (p *realtimeAdmissionProbe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.called = true
	p.subject = realtimeSubject(r)
	w.WriteHeader(http.StatusNoContent)
}

func realtimeAdmissionRequest(method, cookie, authorization string) *http.Request {
	var request *http.Request
	if method == http.MethodPost {
		request = httptest.NewRequest(method, "http://pgbase.test/api/realtime", strings.NewReader(`{}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "http://pgbase.test")
	} else {
		request = httptest.NewRequest(method, "http://pgbase.test/api/realtime", nil)
	}
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: adminDevelopmentCookie, Value: cookie})
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	return request
}

// A same-origin application holding a user bearer token must be admitted as
// that user even when the browser also attaches the administrator cookie.
func TestRealtimeAdmissionPrefersAnExplicitBearerOverTheAdminCookie(t *testing.T) {
	for _, test := range []struct {
		name    string
		method  string
		admin   *fakeAdminAuth
		cookie  string
		bearer  string
		status  int
		subject identity.Kind
	}{
		{name: "GET with a valid admin cookie", method: http.MethodGet, cookie: validSession().RawToken, bearer: "Bearer user-token",
			admin: &fakeAdminAuth{authenticateAdmin: validSession().Administrator, authenticateExpiry: time.Now().Add(time.Hour)}, status: http.StatusNoContent, subject: identity.User},
		{name: "POST without CSRF and a valid admin cookie", method: http.MethodPost, cookie: validSession().RawToken, bearer: "Bearer user-token",
			admin: &fakeAdminAuth{authenticateAdmin: validSession().Administrator, authenticateExpiry: time.Now().Add(time.Hour)}, status: http.StatusNoContent, subject: identity.User},
		{name: "GET with a revoked admin cookie", method: http.MethodGet, cookie: validSession().RawToken, bearer: "Bearer user-token",
			admin: &fakeAdminAuth{authenticateErr: adminauth.ErrInvalidCredentials}, status: http.StatusNoContent, subject: identity.User},
		{name: "cookie-only GET stays an administrator", method: http.MethodGet, cookie: validSession().RawToken,
			admin: &fakeAdminAuth{authenticateAdmin: validSession().Administrator, authenticateExpiry: time.Now().Add(time.Hour)}, status: http.StatusNoContent, subject: identity.Administrator},
		{name: "cookie-only POST still needs CSRF", method: http.MethodPost, cookie: validSession().RawToken,
			admin: &fakeAdminAuth{authenticateAdmin: validSession().Administrator, authenticateExpiry: time.Now().Add(time.Hour)}, status: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := &realtimeAdmissionProbe{}
			handler := optionalRealtimeAdmission(Dependencies{
				AdminAuth: test.admin,
				UserAuth:  &stubUserAuth{},
				PublicURL: mustURL("http://pgbase.test"),
			}, probe)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, realtimeAdmissionRequest(test.method, test.cookie, test.bearer))
			if response.Code != test.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), test.status)
			}
			if test.status != http.StatusNoContent {
				if probe.called {
					t.Fatal("refused request reached the handler")
				}
				return
			}
			if probe.subject.Kind != test.subject {
				t.Fatalf("subject kind=%v, want %v", probe.subject.Kind, test.subject)
			}
		})
	}
}

