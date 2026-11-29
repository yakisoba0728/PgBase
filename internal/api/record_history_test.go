package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/recordops"
)

type fakeRecordHistory struct {
	requests []recordops.HistoryRequest
}

func (f *fakeRecordHistory) History(_ context.Context, request recordops.HistoryRequest) (recordops.HistoryPage, error) {
	f.requests = append(f.requests, request)
	return recordops.HistoryPage{Items: []recordops.HistoryEntry{{Operation: "update", Version: 7, ChangedFields: []string{"title"}}}, NextBefore: 7}, nil
}

func TestRecordHistoryHandlerValidatesPagingAndPassesTheAdministrator(t *testing.T) {
	history := &fakeRecordHistory{}
	handler := recordHistoryHandler(history)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/collections/{collection}/records/{id}/history", handler)
	administrator := uuid.New()
	serve := func(target string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request = request.WithContext(context.WithValue(request.Context(), adminPrincipalKey{}, AdminPrincipal{Administrator: adminauth.Administrator{ID: administrator}}))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	for _, query := range []string{"?before=0", "?before=x", "?limit=0", "?limit=101", "?limit=1&limit=2", "?after=3"} {
		if response := serve("/api/v1/collections/posts/records/r1/history" + query); response.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", query, response.Code)
		}
	}
	if len(history.requests) != 0 {
		t.Fatalf("invalid queries reached the service: %+v", history.requests)
	}
	response := serve("/api/v1/collections/posts/records/r1/history?before=9&limit=5")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body)
	}
	var page struct {
		Items      []map[string]any `json:"items"`
		NextBefore int64            `json:"nextBefore"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.NextBefore != 7 {
		t.Fatalf("page = %s, %v", response.Body, err)
	}
	got := history.requests[0]
	if got.Collection != "posts" || got.PublicID != "r1" || got.Before != 9 || got.Limit != 5 ||
		got.Principal.Kind != recordops.PrincipalAdministrator || got.Principal.ID != administrator {
		t.Fatalf("request = %+v", got)
	}
	unavailable := httptest.NewRecorder()
	recordHistoryHandler(nil).ServeHTTP(unavailable, httptest.NewRequest(http.MethodGet, "/history", nil))
	if unavailable.Code == http.StatusOK {
		t.Fatal("history without a service answered OK")
	}
}
