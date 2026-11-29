package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

const securityPassword = "correct horse battery staple 2026!"

func TestSecuritySQLValuesRemainParametersAndErrorsStaySecretFree(t *testing.T) {
	t.Parallel()

	const attack = "security-value-7f31'); DROP TABLE pgbase_meta.admins; --"
	records := &securityCompilerRecords{
		collection: schema.Collection{
			Name:      "records",
			TableName: "records",
			Fields: []schema.Field{
				{Name: "title", ColumnName: "title", Type: schema.TypeText, Required: true, Ordinal: 0},
				{Name: "metadata", ColumnName: "metadata", Type: schema.TypeJSONB, Ordinal: 1},
			},
		},
		createErr: errors.New("database rejected hostile fixture " + attack),
	}
	auth := &fakeAdminAuth{authenticateAdmin: validSession().Administrator}
	var logs bytes.Buffer
	handler := mustRouter(t, Dependencies{
		Logger:    observability.NewJSONLogger(&logs),
		AdminAuth: auth,
		Records:   records,
		PublicURL: mustURL("http://pgbase.test"),
	})
	body := `{"title":` + mustMarshalSecurityString(t, attack) + `,"metadata":{"note":` + mustMarshalSecurityString(t, attack) + `}}`
	request := securityRequest(t, http.MethodPost, "http://pgbase.test/api/v1/collections/records/records", body)
	request.AddCookie(&http.Cookie{Name: adminCookieName, Value: validSession().RawToken})
	request.Header.Set("Origin", "http://pgbase.test")
	request.Header.Set("X-PgBase-CSRF", adminauth.DeriveCSRFToken(testTokenSecret, validSession().RawToken))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assertSecurityError(t, response, http.StatusInternalServerError, "internal_error", attack, "DROP TABLE")
	if strings.Contains(records.statement.SQL, attack) || strings.Contains(records.statement.SQL, "DROP TABLE") {
		t.Fatalf("compiled SQL contains request value: %q", records.statement.SQL)
	}
	if len(records.statement.Args) != 3 || records.statement.Args[1] != attack {
		t.Fatalf("compiled arguments = %#v, want hostile value only as argument", records.statement.Args)
	}
	assertSecuritySecretsAbsent(t, logs.String(), attack, "DROP TABLE")
}

func TestSecuritySchemaIdentifiersAreRejectedBeforeDDLPlanning(t *testing.T) {
	t.Parallel()

	const attack = `records"; DROP TABLE pgbase_meta.admins; --`
	auth := &fakeAdminAuth{authenticateAdmin: validSession().Administrator}
	var logs bytes.Buffer
	handler := mustRouter(t, Dependencies{
		Logger:    observability.NewJSONLogger(&logs),
		AdminAuth: auth,
		Schema:    securityPlannerService{},
	})
	body := `{"operation":"create","name":` + mustMarshalSecurityString(t, attack) + `,"fields":[{"name":"title","type":"text"}]}`
	request := securityRequest(t, http.MethodPost, "http://pgbase.test/api/admin/collections/plan", body)
	request.AddCookie(&http.Cookie{Name: adminCookieName, Value: validSession().RawToken})
	request.Header.Set("Origin", "http://pgbase.test")
	request.Header.Set("X-PgBase-CSRF", adminauth.DeriveCSRFToken(testTokenSecret, validSession().RawToken))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assertSecurityError(t, response, http.StatusUnprocessableEntity, "validation_failed", attack, "DROP TABLE")
	assertSecuritySecretsAbsent(t, logs.String(), attack, "DROP TABLE")
}

func TestSecurityStrictJSONBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		tooLong bool
	}{
		{
			name: "unknown field",
			body: `{"email":"admin@example.test","password":"correct horse battery staple","role":"security-unknown-field-7f31"}`,
		},
		{
			name:    "oversized body",
			body:    `{"email":"admin@example.test","password":"security-oversized-body-7f31` + strings.Repeat("x", maxJSONBodyBytes) + `"}`,
			tooLong: true,
		},
		{
			name: "duplicate key",
			body: `{"email":"admin@example.test","email":"admin2@example.test","password":"correct horse battery staple"}`,
		},
		{
			name: "duplicate nested key",
			body: `{"email":"admin@example.test","password":"correct horse battery staple","extra":{"role":"safe","role":"security-dup-7f31"}}`,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			auth := &fakeAdminAuth{loginSession: validSession()}
			var logs bytes.Buffer
			handler := mustRouter(t, Dependencies{Logger: observability.NewJSONLogger(&logs), AdminAuth: auth, PublicURL: mustURL("http://pgbase.test")})
			request := securityRequest(t, http.MethodPost, "http://pgbase.test/api/admin/auth/login", test.body)
			request.Header.Set("Origin", "http://pgbase.test")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			status, code := http.StatusBadRequest, "invalid_request"
			if test.tooLong {
				status, code = http.StatusRequestEntityTooLarge, "request_too_large"
			}
			assertSecurityError(t, response, status, code, "security-", "7f31")
			assertSecuritySecretsAbsent(t, logs.String(), "security-", "7f31")
			if auth.loginCalls != 0 {
				t.Fatalf("Login() calls = %d, want 0", auth.loginCalls)
			}
		})
	}
}

// TestSecurityOversizedBodyIsRejectedForEveryContentTypeSpelling covers the
// unauthenticated login route with Content-Type values that mime.ParseMediaType
// still reads as application/json. bodyLimitMiddleware once gated on a prefix
// match, so any of these headers let decodeStrictJSON read an unbounded body.
func TestSecurityOversizedBodyIsRejectedForEveryContentTypeSpelling(t *testing.T) {
	t.Parallel()

	body := `{"email":"admin@example.test","password":"security-oversized-content-type-7f31` + strings.Repeat("x", maxJSONBodyBytes) + `"}`
	tests := []struct {
		name        string
		contentType string
	}{
		{name: "canonical", contentType: "application/json"},
		{name: "no break space prefix", contentType: "\u00a0application/json"},
		{name: "next line prefix", contentType: "\u0085application/json"},
		{name: "vertical tab prefix", contentType: "\vapplication/json"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			auth := &fakeAdminAuth{loginSession: validSession()}
			var logs bytes.Buffer
			handler := mustRouter(t, Dependencies{Logger: observability.NewJSONLogger(&logs), AdminAuth: auth, PublicURL: mustURL("http://pgbase.test")})
			request := securityRequestWithContentType(t, http.MethodPost, "http://pgbase.test/api/admin/auth/login", body, test.contentType)
			request.Header.Set("Origin", "http://pgbase.test")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			assertSecurityError(t, response, http.StatusRequestEntityTooLarge, "request_too_large", "security-", "7f31")
			assertSecuritySecretsAbsent(t, logs.String(), "security-", "7f31")
			if auth.loginCalls != 0 {
				t.Fatalf("Login() calls = %d, want 0", auth.loginCalls)
			}
		})
	}
}

func TestSecurityCredentialRoutesReadNoMoreThanTheSmallBodyBudget(t *testing.T) {
	t.Parallel()

	body := `{"setupToken":"secret","email":"admin@example.test","password":"` +
		strings.Repeat("x", maximumCredentialRequestBytes) + `"}`
	contentTypes := []string{
		"application/json",
		"\u00a0application/json",
		"\u0085application/json",
		"\vapplication/json",
	}
	for _, path := range []string{
		"/api/admin/setup",
		"/api/admin/auth/login",
		"/api/admin/login",
	} {
		for _, contentType := range contentTypes {
			path, contentType := path, contentType
			t.Run(path+"/"+contentType, func(t *testing.T) {
				t.Parallel()
				auth := &fakeAdminAuth{setupSession: validSession(), loginSession: validSession()}
				handler := mustRouter(t, Dependencies{AdminAuth: auth, PublicURL: mustURL("http://pgbase.test")})
				counter := &countingReadCloser{ReadCloser: io.NopCloser(strings.NewReader(body))}
				request := httptest.NewRequest(http.MethodPost, "http://pgbase.test"+path, nil)
				request.Body = counter
				request.ContentLength = int64(len(body))
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("Origin", "http://pgbase.test")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)

				assertSecurityError(t, response, http.StatusRequestEntityTooLarge, "request_too_large")
				if auth.setupCalls != 0 || auth.loginCalls != 0 {
					t.Fatalf("credential service calls setup=%d login=%d", auth.setupCalls, auth.loginCalls)
				}
				// MaxBytesReader consumes at most one sentinel byte past the public
				// budget in order to prove that the body is oversized.
				if counter.read > maximumCredentialRequestBytes+1 {
					t.Fatalf("underlying body reads = %d, want at most %d", counter.read, maximumCredentialRequestBytes+1)
				}
			})
		}
	}
}

type countingReadCloser struct {
	io.ReadCloser
	read int64
}

func (r *countingReadCloser) Read(buffer []byte) (int, error) {
	read, err := r.ReadCloser.Read(buffer)
	r.read += int64(read)
	return read, err
}

func TestSecurityStrictJSONRejectsPostgreSQLIncompatibleUnicode(t *testing.T) {
	tests := []struct {
		name string
		body []byte
	}{
		{name: "invalid UTF-8", body: append([]byte(`{"email":"admin@example.test","password":"`), 0xff, '"', '}')},
		{name: "NUL escape", body: []byte(`{"email":"admin@example.test","password":"before\u0000after"}`)},
		{name: "unpaired high surrogate", body: []byte(`{"email":"admin@example.test","password":"\ud800"}`)},
		{name: "unpaired low surrogate", body: []byte(`{"email":"admin@example.test","password":"\udc00"}`)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			auth := &fakeAdminAuth{loginSession: validSession()}
			handler := mustRouter(t, Dependencies{AdminAuth: auth, PublicURL: mustURL("http://pgbase.test")})
			request := httptest.NewRequest(http.MethodPost, "http://pgbase.test/api/admin/auth/login", bytes.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Origin", "http://pgbase.test")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			assertSecurityError(t, response, http.StatusBadRequest, "invalid_request")
			if auth.loginCalls != 0 {
				t.Fatalf("Login() calls = %d, want 0", auth.loginCalls)
			}
		})
	}
}

func TestSecurityAdminSessionOriginAndCSRFBypassesAreRejected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		method         string
		path           string
		origin         []string
		cookie         string
		csrf           string
		remoteAddress  string
		forwardedProto string
		trustedProxy   bool
		authError      error
		wantStatus     int
		wantCode       string
	}{
		{name: "missing session", method: http.MethodGet, path: "/api/admin/session", wantStatus: http.StatusUnauthorized, wantCode: "authentication_required"},
		{name: "forged session", method: http.MethodGet, path: "/api/admin/session", cookie: "security-forged-session-7f31", authError: adminauth.ErrInvalidCredentials, wantStatus: http.StatusUnauthorized, wantCode: "authentication_required"},
		{name: "missing origin", method: http.MethodPost, path: "/api/admin/auth/logout", cookie: validSession().RawToken, csrf: validCSRF(), wantStatus: http.StatusForbidden, wantCode: "origin_rejected"},
		{name: "cross origin", method: http.MethodPost, path: "/api/admin/auth/logout", origin: []string{"https://evil.example"}, cookie: validSession().RawToken, csrf: validCSRF(), wantStatus: http.StatusForbidden, wantCode: "origin_rejected"},
		{name: "duplicate origin", method: http.MethodPost, path: "/api/admin/auth/logout", origin: []string{"http://pgbase.test", "http://pgbase.test"}, cookie: validSession().RawToken, csrf: validCSRF(), wantStatus: http.StatusForbidden, wantCode: "origin_rejected"},
		{name: "untrusted forwarded proto", method: http.MethodPost, path: "/api/admin/auth/logout", origin: []string{"https://pgbase.test"}, cookie: validSession().RawToken, csrf: validCSRF(), remoteAddress: "198.51.100.8:4000", forwardedProto: "https", trustedProxy: true, wantStatus: http.StatusForbidden, wantCode: "origin_rejected"},
		{name: "missing csrf", method: http.MethodPost, path: "/api/admin/auth/logout", origin: []string{"http://pgbase.test"}, cookie: validSession().RawToken, wantStatus: http.StatusForbidden, wantCode: "csrf_rejected"},
		{name: "wrong csrf", method: http.MethodPost, path: "/api/admin/auth/logout", origin: []string{"http://pgbase.test"}, cookie: validSession().RawToken, csrf: "security-wrong-csrf-7f31", wantStatus: http.StatusForbidden, wantCode: "csrf_rejected"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			auth := &fakeAdminAuth{authenticateAdmin: validSession().Administrator, authenticateErr: test.authError}
			var logs bytes.Buffer
			dependencies := Dependencies{
				Logger:    observability.NewJSONLogger(&logs),
				AdminAuth: auth,
				PublicURL: mustURL("http://pgbase.test"),
			}
			if test.trustedProxy {
				dependencies.PublicURL = nil
				dependencies.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
			}
			handler := mustRouter(t, dependencies)
			request := httptest.NewRequest(test.method, "http://pgbase.test"+test.path, nil)
			if test.remoteAddress != "" {
				request.RemoteAddr = test.remoteAddress
			}
			if test.forwardedProto != "" {
				request.Header.Set("X-Forwarded-Proto", test.forwardedProto)
			}
			for _, origin := range test.origin {
				request.Header.Add("Origin", origin)
			}
			if test.cookie != "" {
				request.AddCookie(&http.Cookie{Name: adminCookieName, Value: test.cookie})
			}
			if test.csrf != "" {
				request.Header.Set("X-PgBase-CSRF", test.csrf)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			assertSecurityError(t, response, test.wantStatus, test.wantCode, test.cookie, test.csrf, "security-")
			assertSecuritySecretsAbsent(t, logs.String(), test.cookie, test.csrf, "security-")
		})
	}
}

func TestSecurityForwardedAddressesRespectTrustedProxyBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		remoteAddress string
		forwardedFor  string
		wantSubject   string
		wantStatus    int
		wantCode      string
		wantCalls     int
		sensitive     []string
	}{
		{
			name:          "untrusted peer cannot spoof its address",
			remoteAddress: "198.51.100.8:4000",
			forwardedFor:  "203.0.113.99",
			wantSubject:   "198.51.100.8",
			wantStatus:    http.StatusUnauthorized,
			wantCode:      "invalid_credentials",
			wantCalls:     1,
			sensitive:     []string{"203.0.113.99"},
		},
		{
			name:          "trusted proxy chain selects the first untrusted address",
			remoteAddress: "10.0.0.9:4000",
			forwardedFor:  "203.0.113.50, 10.0.0.5",
			wantSubject:   "203.0.113.50",
			wantStatus:    http.StatusUnauthorized,
			wantCode:      "invalid_credentials",
			wantCalls:     1,
			sensitive:     []string{"203.0.113.50", "10.0.0.5"},
		},
		{
			name:          "malformed entry beyond the first untrusted hop is not read",
			remoteAddress: "10.0.0.9:4000",
			forwardedFor:  "security-left-garbage, 203.0.113.50",
			wantSubject:   "203.0.113.50",
			wantStatus:    http.StatusUnauthorized,
			wantCode:      "invalid_credentials",
			wantCalls:     1,
			sensitive:     []string{"203.0.113.50", "security-left-garbage"},
		},
		{
			name:          "malformed trusted proxy chain is rejected",
			remoteAddress: "10.0.0.9:4000",
			forwardedFor:  "203.0.113.50, security-malformed-forwarded-7f31",
			wantStatus:    http.StatusBadRequest,
			wantCode:      "invalid_request",
			sensitive:     []string{"203.0.113.50", "security-malformed-forwarded-7f31"},
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			auth := &fakeAdminAuth{loginErr: adminauth.ErrInvalidCredentials}
			var logs bytes.Buffer
			handler := mustRouter(t, Dependencies{
				Logger:         observability.NewJSONLogger(&logs),
				AdminAuth:      auth,
				PublicURL:      mustURL("http://pgbase.test"),
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			})
			request := securityRequest(t, http.MethodPost, "http://pgbase.test/api/admin/auth/login", `{"email":"admin@example.test","password":"correct horse battery staple"}`)
			request.Header.Set("Origin", "http://pgbase.test")
			request.Header.Set("X-Forwarded-For", test.forwardedFor)
			request.RemoteAddr = test.remoteAddress
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			sensitive := append([]string{"security-", test.forwardedFor}, test.sensitive...)
			assertSecurityError(t, response, test.wantStatus, test.wantCode, sensitive...)
			assertSecuritySecretsAbsent(t, logs.String(), sensitive...)
			if auth.loginCalls != test.wantCalls {
				t.Fatalf("Login() calls = %d, want %d", auth.loginCalls, test.wantCalls)
			}
			if auth.loginSubject != test.wantSubject {
				t.Fatalf("Login() subject = %q, want %q", auth.loginSubject, test.wantSubject)
			}
		})
	}
}

func TestSecurityJSONErrorsAndStructuredLogsRedactSecrets(t *testing.T) {
	t.Parallel()

	const databaseURL = "postgres://admin:security-db-password-7f31@db.example/private?sslmode=require"
	const authorization = "Bearer security-authorization-7f31"
	const sqlText = "SELECT security_private FROM pgbase_meta.admins"
	hostile := errors.New(databaseURL + " " + authorization + " " + sqlText)
	auth := &fakeAdminAuth{authenticateAdmin: validSession().Administrator}
	var requestLogs bytes.Buffer
	handler := mustRouter(t, Dependencies{
		Logger:    observability.NewJSONLogger(&requestLogs),
		AdminAuth: auth,
		Records:   securityErrorRecords{err: hostile},
	})
	request := httptest.NewRequest(http.MethodGet, "http://pgbase.test/api/v1/collections/records/records/018f1f09-7b44-7cc1-98e8-6f9a46a17d21", nil)
	request.AddCookie(&http.Cookie{Name: adminCookieName, Value: validSession().RawToken})
	request.Header.Set("Authorization", authorization)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assertSecurityError(t, response, http.StatusInternalServerError, "internal_error", databaseURL, "security-db-password-7f31", authorization, sqlText)
	assertSecuritySecretsAbsent(t, requestLogs.String(), databaseURL, "security-db-password-7f31", authorization, "security-authorization-7f31", sqlText)

	var redactionLogs bytes.Buffer
	logger := observability.NewJSONLogger(&redactionLogs)
	logger.Error("database operation failed", "error", errors.New(databaseURL+" "+authorization), "authorization", authorization)
	assertSecuritySecretsAbsent(t, redactionLogs.String(), databaseURL, "security-db-password-7f31", authorization, "security-authorization-7f31")
}

type securityCompilerRecords struct {
	collection schema.Collection
	statement  query.Statement
	createErr  error
}

func (*securityCompilerRecords) List(context.Context, recordops.ListRequest) (recordops.RecordPage, error) {
	panic("unexpected List call")
}

func (*securityCompilerRecords) Get(context.Context, recordops.GetRequest) (recordops.Record, error) {
	panic("unexpected Get call")
}

func (r *securityCompilerRecords) Create(_ context.Context, request recordops.CreateRequest) (recordops.MutationResult, error) {
	statement, err := query.CompileInsert(r.collection, request.Input, uuid.MustParse("018f1f09-7b44-7cc1-98e8-6f9a46a17d21"))
	if err != nil {
		return recordops.MutationResult{}, err
	}
	r.statement = statement
	return recordops.MutationResult{}, r.createErr
}

func (*securityCompilerRecords) Update(context.Context, recordops.UpdateRequest) (recordops.MutationResult, error) {
	panic("unexpected Update call")
}

func (*securityCompilerRecords) Delete(context.Context, recordops.DeleteRequest) (recordops.MutationResult, error) {
	panic("unexpected Delete call")
}

type securityPlannerService struct{}

func (securityPlannerService) Preview(_ context.Context, change schema.Change) (schema.Plan, error) {
	return schema.CompilePlan(schema.Catalog{Collections: map[string]schema.Collection{}}, change)
}

func (securityPlannerService) Catalog(context.Context) (schema.Catalog, error) {
	panic("unexpected Catalog call")
}

func (securityPlannerService) Apply(context.Context, schema.ApplyIntent) (schema.ApplyResult, error) {
	panic("unexpected Apply call")
}

func (securityPlannerService) OperationStatus(context.Context, schema.OperationRef) (schema.OperationReceipt, error) {
	panic("unexpected OperationStatus call")
}

func (securityPlannerService) ListOperations(context.Context, schema.OperationQuery) (schema.OperationPage, error) {
	panic("unexpected ListOperations call")
}

type securityErrorRecords struct{ err error }

func (r securityErrorRecords) List(context.Context, recordops.ListRequest) (recordops.RecordPage, error) {
	return recordops.RecordPage{}, r.err
}

func (r securityErrorRecords) Get(context.Context, recordops.GetRequest) (recordops.Record, error) {
	return recordops.Record{}, r.err
}

func (r securityErrorRecords) Create(context.Context, recordops.CreateRequest) (recordops.MutationResult, error) {
	return recordops.MutationResult{}, r.err
}

func (r securityErrorRecords) Update(context.Context, recordops.UpdateRequest) (recordops.MutationResult, error) {
	return recordops.MutationResult{}, r.err
}

func (r securityErrorRecords) Delete(context.Context, recordops.DeleteRequest) (recordops.MutationResult, error) {
	return recordops.MutationResult{}, r.err
}

func newSecurityDatabase(t *testing.T) *database.Pool {
	t.Helper()
	pool, err := database.Open(context.Background(), testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatalf("open security database: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.New(pool, nil).Up(context.Background()); err != nil {
		t.Fatalf("migrate security database: %v", err)
	}
	return pool
}

func securityRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	return securityRequestWithContentType(t, method, target, body, "application/json")
}

// securityRequestWithContentType sets the Content-Type header verbatim so a test
// can exercise a spelling the decoder accepts but a prefix match does not.
func securityRequestWithContentType(t *testing.T, method, target, body, contentType string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	return request
}

func mustMarshalSecurityString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return string(encoded)
}

func validCSRF() string {
	return adminauth.DeriveCSRFToken(testTokenSecret, validSession().RawToken)
}

func differentSecurityCharacter(value byte) string {
	if value == 'A' {
		return "B"
	}
	return "A"
}

func assertSecurityError(t *testing.T, response *httptest.ResponseRecorder, wantStatus int, wantCode string, secrets ...string) {
	t.Helper()
	if response.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, wantStatus, response.Body.String())
	}
	assertErrorCode(t, response.Body.Bytes(), wantCode)
	assertSecuritySecretsAbsent(t, response.Body.String(), secrets...)
}

func assertSecuritySecretsAbsent(t *testing.T, output string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(output, secret) {
			t.Fatalf("output leaked %q: %s", secret, output)
		}
	}
}
