package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A body cut off at its route's cap answers the documented 413, whichever
// handler-specific writer reports the unreadable body.
func TestOversizedJSONBodyAnswersRequestTooLarge(t *testing.T) {
	auth := &fakeAdminAuth{authenticateAdmin: validSession().Administrator}
	handler := mustRouter(t, recordTestDependencies(auth, &fakeRecordService{}))
	body := `{"title":"` + strings.Repeat("x", maximumRecordRequestBytes) + `"}`
	request := authenticatedRecordRequest(http.MethodPatch, "/api/v1/collections/posts/records/first", body, true)
	request.ContentLength = -1
	request.Body = io.NopCloser(strings.NewReader(body))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	assertErrorCode(t, response.Body.Bytes(), "request_too_large")

	request = authenticatedRecordRequest(http.MethodPatch, "/api/v1/collections/posts/records/first", `{"title":`, true)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("malformed body status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBatchAnnouncingAnOversizedBodyAnswersRequestTooLarge(t *testing.T) {
	service := &hookBatchService{}
	handler := mustRouter(t, recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, service))
	request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", `{"requests":[]}`, true)
	request.ContentLength = maximumBatchRequestBytes + 1
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge || service.calls != 0 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, service.calls, response.Body.String())
	}
	assertErrorCode(t, response.Body.Bytes(), "request_too_large")
}

// A subscription replacement must fit the 1000 topics the broker accepts, so
// its body cap cannot be the 16 KiB credential cap.
func TestRealtimeSubscriptionCapFitsTheTopicLimit(t *testing.T) {
	topics := make([]string, 1000)
	for index := range topics {
		topics[index] = fmt.Sprintf("posts/0190f7a2-6b1c-7d4e-8f00-%012d?filter=%s", index, "published%3Dtrue")
	}
	body, err := json.Marshal(map[string]any{"clientId": "0190f7a2-6b1c-7d4e-8f00-000000000000", "subscriptions": topics})
	if err != nil {
		t.Fatal(err)
	}
	for _, declared := range realtimeSessionRoutes(Dependencies{Realtime: &sessionRealtimeStub{}}) {
		if declared.method != http.MethodPost {
			continue
		}
		if int64(len(body)) > declared.maximumRequestBytes {
			t.Fatalf("1000 record topics take %d bytes, over the %d byte cap", len(body), declared.maximumRequestBytes)
		}
		return
	}
	t.Fatal("realtime POST route not declared")
}
