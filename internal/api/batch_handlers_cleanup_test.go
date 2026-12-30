package api

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

type blockingBatchCleanupFiles struct {
	FileService
	seen chan context.Context
}

func TestMultipartBatchRequestsUseStrictJSONValidation(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"requests":[],"unexpected":true}`},
		{name: "duplicate field", body: `{"requests":[],"requests":[{"method":"POST","url":"/api/v1/collections/posts/records","body":{}}]}`},
		{name: "trailing document", body: `{"requests":[]} {"requests":[]}`},
		{name: "invalid unicode", body: "{\"requests\":[{\"method\":\"\xff\",\"url\":\"/api/v1/collections/posts/records\",\"body\":{}}]}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreateFormField("requests")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(test.body)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest("POST", "/api/v1/collections/batch", &body)
			request.Header.Set("Content-Type", writer.FormDataContentType())

			staged := namedStagedFiles{}
			_, err = (recordEndpoints{files: &blockingBatchCleanupFiles{}}).decodeBatch(request, identity.Subject{}, staged)
			if err == nil || len(staged) != 0 {
				t.Fatalf("decodeBatch error=%v staged=%v", err, staged)
			}
		})
	}
}

func (f *blockingBatchCleanupFiles) Cleanup(ctx context.Context, _ []filestore.StagedFile) error {
	f.seen <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestBatchCleanupUsesFreshBoundedContextAfterRequestCancellation(t *testing.T) {
	request := httptest.NewRequest("POST", "/api/v1/collections/widgets/records/batch", nil)
	canceled, cancel := context.WithCancel(request.Context())
	cancel()
	request = request.WithContext(canceled)
	files := &blockingBatchCleanupFiles{seen: make(chan context.Context, 1)}
	done := make(chan struct{})
	go func() {
		(recordEndpoints{files: files}).cleanupStaged(request, namedStagedFiles{"file": {}})
		close(done)
	}()
	ctx := <-files.seen
	if err := ctx.Err(); err != nil {
		t.Fatalf("cleanup inherited request cancellation: %v", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > batchStagedCleanupTimeout+100*time.Millisecond {
		t.Fatalf("cleanup deadline = %v, present=%t", deadline, ok)
	}
	select {
	case <-done:
	case <-time.After(batchStagedCleanupTimeout + time.Second):
		t.Fatal("cleanup did not return at its bounded deadline")
	}
}

type trackingBatchFiles struct {
	admissionFiles
	actions []string
}

func (f *trackingBatchFiles) IsFileField(_ context.Context, _ uuid.UUID, field string) (bool, error) {
	return field == "cover", nil
}

func (f *trackingBatchFiles) CompleteStaged(_ []filestore.StagedFile, _ error) {
	f.actions = append(f.actions, "complete")
}

func (f *trackingBatchFiles) Cleanup(_ context.Context, _ []filestore.StagedFile) error {
	f.actions = append(f.actions, "cleanup")
	return nil
}

func TestMultipartBatchCleansUpStagedFilesOnEveryExit(t *testing.T) {
	const valid = `{"operations":[{"operation":"create","collection":"open","input":{"cover":{"$file":"file0"}}}]}`
	const unreferenced = `{"operations":[{"operation":"create","collection":"open","input":{}}]}`
	for _, tc := range []struct {
		name, input string
		service     RecordService
		status      int
		actions     []string
	}{
		{"invalid binding", unreferenced, &hookBatchService{}, http.StatusBadRequest, []string{"cleanup"}},
		{"service panic", valid, &panicLifecycleBatchService{}, http.StatusInternalServerError, []string{"cleanup"}},
		{"committed", valid, &hookBatchService{}, http.StatusOK, []string{"complete", "cleanup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &trackingBatchFiles{}
			d := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, tc.service)
			d.MaximumFileUploadBytes = 1024
			d.Files = files
			body, contentType := multipartBatchBodySized(t, tc.input, 0, 1, 8)
			request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", body.String(), true)
			request.Header.Set("Content-Type", contentType)
			response := httptest.NewRecorder()
			mustRouter(t, d).ServeHTTP(response, request)
			if response.Code != tc.status || files.stages != 1 || !slices.Equal(files.actions, tc.actions) {
				t.Fatalf("status=%d stages=%d actions=%v body=%s", response.Code, files.stages, files.actions, response.Body)
			}
		})
	}
}

// Closing the supplied file simulates a backend that has staged a file
// successfully but leaves the temporary spool unable to close cleanly.
type closingBatchFiles struct{ trackingBatchFiles }

func (f *closingBatchFiles) Stage(ctx context.Context, principal identity.Subject, upload filestore.Upload) (filestore.StagedFile, error) {
	file, err := f.admissionFiles.Stage(ctx, principal, upload)
	if err == nil {
		err = upload.Body.(*os.File).Close()
	}
	return file, err
}

func TestMultipartBatchCleansUpAfterSpoolCloseFailure(t *testing.T) {
	probe := newTempDirProbe(t)
	files := &closingBatchFiles{}
	service := &hookBatchService{}
	d := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, service)
	d.Files = files
	d.MaximumFileUploadBytes = 1024
	body, contentType := multipartBatchBodySized(t, `{"operations":[{"operation":"create","collection":"open","input":{"cover":{"$file":"file0"}}}]}`, 0, 1, 8)
	request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", body.String(), true)
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	mustRouter(t, d).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || service.calls != 0 || files.stages != 1 || !slices.Equal(files.actions, []string{"cleanup"}) || probe.left() != 0 {
		t.Fatalf("status=%d calls=%d stages=%d actions=%v spools=%d", response.Code, service.calls, files.stages, files.actions, probe.left())
	}
}
