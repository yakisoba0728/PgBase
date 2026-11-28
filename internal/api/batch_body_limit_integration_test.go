//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

// With runtime settings wired, as in production, a JSON batch announcing more
// than the 48 MiB document cap is refused before the service sees it, even
// though the configured multipart maxBodyBytes is 148 MiB.
func TestJSONBatchKeepsTheDocumentCapWithRuntimeSettings(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	settings, err := runtimesettings.New(ctx, pool, []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.Get().Batch.MaxBodyBytes; got <= maximumBatchRequestBytes {
		t.Fatalf("default maxBodyBytes = %d, want above the JSON cap", got)
	}
	service := &hookBatchService{}
	dependencies := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, service)
	dependencies.RuntimeSettings = settings
	handler := mustRouter(t, dependencies)

	request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", `{"requests":[{"method":"DELETE","url":"/api/v1/collections/posts/records/first"}]}`, true)
	request.ContentLength = maximumBatchRequestBytes + 1
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code < 400 || response.Code >= 500 || service.calls != 0 {
		t.Fatalf("oversized JSON batch: status=%d calls=%d body=%s", response.Code, service.calls, response.Body.String())
	}

	request = authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", `{"requests":[{"method":"DELETE","url":"/api/v1/collections/posts/records/first"}]}`, true)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || service.calls != 1 {
		t.Fatalf("small JSON batch: status=%d calls=%d body=%s", response.Code, service.calls, response.Body.String())
	}
}
