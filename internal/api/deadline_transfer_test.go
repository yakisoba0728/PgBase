package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// transferTestServer runs handler under the rolling transfer deadline on a
// real connection whose fixed server timeouts are far shorter than the
// transfers the tests make, the way the 15s/30s production timeouts are far
// shorter than a large file on a slow link.
func transferTestServer(t *testing.T, idle time.Duration, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(applyTransferDeadline(idle, time.Minute, handler))
	server.Config.ReadTimeout = 60 * time.Millisecond
	server.Config.WriteTimeout = 80 * time.Millisecond
	server.Start()
	t.Cleanup(server.Close)
	return server
}

type uploadResult struct {
	bytes int64
	err   error
}

func countingUploadHandler(results chan<- uploadResult) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		results <- uploadResult{bytes: n, err: err}
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
}

func trickleUpload(t *testing.T, url string, chunk, chunks int, gap time.Duration) (*http.Response, error) {
	t.Helper()
	reader, writer := io.Pipe()
	go func() {
		payload := bytes.Repeat([]byte("x"), chunk)
		for range chunks {
			if _, err := writer.Write(payload); err != nil {
				writer.CloseWithError(err)
				return
			}
			time.Sleep(gap)
		}
		writer.Close()
	}()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	return http.DefaultClient.Do(request)
}

func TestTransferDeadlineLetsAProgressingUploadOutliveTheServerReadTimeout(t *testing.T) {
	results := make(chan uploadResult, 1)
	server := transferTestServer(t, 200*time.Millisecond, countingUploadHandler(results))
	const chunk, chunks = transferProgressBytes + 1024, 8
	response, err := trickleUpload(t, server.URL, chunk, chunks, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	response.Body.Close()
	result := <-results
	if response.StatusCode != http.StatusCreated || result.err != nil || result.bytes != chunk*chunks {
		t.Fatalf("status=%d read=%d err=%v, want %d bytes", response.StatusCode, result.bytes, result.err, chunk*chunks)
	}
}

func TestTransferDeadlineStillCutsOffAClientThatStopsMakingProgress(t *testing.T) {
	results := make(chan uploadResult, 1)
	server := transferTestServer(t, 150*time.Millisecond, countingUploadHandler(results))
	// A few bytes per gap never reaches the progress floor, so the deadline
	// is never moved and the slow-drip body is cut off.
	response, err := trickleUpload(t, server.URL, 512, 40, 20*time.Millisecond)
	if err == nil {
		response.Body.Close()
	}
	select {
	case result := <-results:
		if result.err == nil {
			t.Fatalf("slow-drip upload read %d bytes without error", result.bytes)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow-drip upload was never cut off")
	}
}

func TestTransferDeadlineLetsADownloadOutliveTheServerWriteTimeout(t *testing.T) {
	const chunk, chunks = 32 << 10, 8
	server := transferTestServer(t, 200*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(chunk*chunks))
		payload := bytes.Repeat([]byte("y"), chunk)
		for range chunks {
			if _, err := w.Write(payload); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			time.Sleep(30 * time.Millisecond)
		}
	}))
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || len(body) != chunk*chunks {
		t.Fatalf("download read %d of %d bytes: %v", len(body), chunk*chunks, err)
	}
}

// A response written long after the deadlines were installed, such as the 201
// an upload sends once its body has been stored, still gets a fresh window.
func TestTransferDeadlineGivesTheFinalResponseAFreshWriteWindow(t *testing.T) {
	server := transferTestServer(t, 100*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

// A writer that cannot move connection deadlines, such as an embedder's test
// recorder, has no server timeout to lift, so the transfer is still served.
func TestTransferDeadlineServesWritersWithoutDeadlineControl(t *testing.T) {
	var bounded bool
	response := httptest.NewRecorder()
	applyDeadline(deadlineTransfer, time.Second, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, bounded = r.Context().Deadline()
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/files/id", nil))
	if response.Code != http.StatusNoContent || !bounded {
		t.Fatalf("status=%d bounded=%t", response.Code, bounded)
	}
}

func TestPublicStaticFilesRunUnderTheTransferDeadline(t *testing.T) {
	const chunk, chunks = 32 << 10, 6
	static := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(chunk*chunks))
		payload := bytes.Repeat([]byte("z"), chunk)
		for range chunks {
			if _, err := w.Write(payload); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			time.Sleep(30 * time.Millisecond)
		}
	})
	handler, err := NewRouter(completeDependencies(Dependencies{PublicStatic: static}))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Config.WriteTimeout = 80 * time.Millisecond
	server.Start()
	t.Cleanup(server.Close)
	response, err := http.Get(server.URL + "/video.mp4")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || len(body) != chunk*chunks {
		t.Fatalf("public static read %d of %d bytes: %v", len(body), chunk*chunks, err)
	}
}
