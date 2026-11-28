package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/filestore"
)

func TestStorageErrorExplainsBucketThatDeniesMissingObjects(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/admin/storage/files/test", nil)
	writeStorageError(recorder, request, fmt.Errorf("%w: AccessDenied", filestore.ErrStorageMissingObjectDenied))
	var body struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusServiceUnavailable || body.Error.Code != "storage_unavailable" || !strings.Contains(body.Error.Message, "s3:ListBucket") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
