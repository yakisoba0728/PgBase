package filestore

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// strictS3Server behaves like AWS S3 for the purpose of these tests: a
// PutObject without Content-Length, or with a chunked body, is refused.
type strictS3Server struct {
	mu      sync.Mutex
	objects map[string][]byte
	refused int
	// denyMissing answers a GET of a missing key the way AWS does for
	// credentials without s3:ListBucket.
	denyMissing bool
}

func (s *strictS3Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		if r.ContentLength < 0 || slices.Contains(r.TransferEncoding, "chunked") {
			s.refused++
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NotImplemented</Code><Message>A header you provided implies functionality that is not implemented</Message></Error>`)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.objects[r.URL.Path] = body
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		body, ok := s.objects[r.URL.Path]
		if !ok && s.denyMissing {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
			return
		}
		_, _ = w.Write(body)
	case http.MethodDelete:
		delete(s.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func newStrictS3Store(t *testing.T) (*S3Store, *strictS3Server) {
	t.Helper()
	server := &strictS3Server{objects: make(map[string][]byte)}
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	store, err := NewS3Store(t.Context(), S3Config{Bucket: "bucket", Region: "us-east-1", Endpoint: httpServer.URL, AccessKey: "access", SecretKey: "secret", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	return store, server
}

// onlyReader hides every interface but io.Reader, like the TeeReader that
// writeVerifiedUpload hands to the store.
type onlyReader struct{ io.Reader }

func TestUploadToS3SendsContentLengthForStreamedBody(t *testing.T) {
	store, server := newStrictS3Store(t)
	controller := &StorageController{}
	for name, objects := range map[string]ObjectStore{"store": store, "controller": controller} {
		t.Run(name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), storageLeaseContextKey{}, storageLease{controller: controller, store: store})
			service := &Service{objects: objects, options: Options{MaximumBytes: 1 << 20}}
			body := strings.Repeat("streamed text ", 100)
			digest := sha256.Sum256([]byte(body))
			key := "objects/00000000-0000-0000-0000-00000000000" + map[string]string{"store": "1", "controller": "2"}[name]
			file := File{ObjectKey: key, Size: int64(len(body)), SHA256: digest, ContentType: "text/plain"}
			if err := service.writeVerifiedUpload(ctx, file, onlyReader{strings.NewReader(body)}); err != nil {
				t.Fatalf("upload: %v (refused=%d)", err, server.refused)
			}
			server.mu.Lock()
			stored := string(server.objects["/bucket/"+key])
			server.mu.Unlock()
			if stored != body {
				t.Fatalf("stored %d bytes, want %d", len(stored), len(body))
			}
		})
	}
}

func TestUploadToS3RejectsBodyThatDiffersFromDeclaredSize(t *testing.T) {
	store, _ := newStrictS3Store(t)
	service := &Service{objects: store, options: Options{MaximumBytes: 1 << 20}}
	for name, declared := range map[string]int64{"short": 64, "long": 4} {
		t.Run(name, func(t *testing.T) {
			body := "sixteen  bytes.."
			digest := sha256.Sum256([]byte(body))
			file := File{ObjectKey: "objects/00000000-0000-0000-0000-000000000003", Size: declared, SHA256: digest, ContentType: "text/plain"}
			if err := service.writeVerifiedUpload(t.Context(), file, onlyReader{strings.NewReader(body)}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("upload error = %v, want ErrInvalid", err)
			}
		})
	}
}

type sizedRecordingStore struct {
	migrationMemoryStore
	sizes    map[string]int64
	seekable bool
}

func (s *sizedRecordingStore) PutSized(ctx context.Context, key string, body io.Reader, size int64) error {
	s.mu.Lock()
	s.sizes[key] = size
	_, s.seekable = body.(io.Seeker)
	s.mu.Unlock()
	return s.Put(ctx, key, body)
}

func TestStorageProbeUsesSizedStreamedUpload(t *testing.T) {
	store := &sizedRecordingStore{migrationMemoryStore: migrationMemoryStore{values: make(map[string][]byte)}, sizes: make(map[string]int64)}
	if err := probeStore(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if len(store.sizes) != 1 || store.seekable {
		t.Fatalf("probe sizes=%v seekable=%v, want one sized non-seekable upload", store.sizes, store.seekable)
	}
	for _, size := range store.sizes {
		if size != 32 {
			t.Fatalf("probe size=%d", size)
		}
	}
}

func TestStorageProbeAgainstStrictS3(t *testing.T) {
	store, server := newStrictS3Store(t)
	if err := probeStore(t.Context(), store); err != nil {
		t.Fatalf("probe: %v (refused=%d)", err, server.refused)
	}
	if len(server.objects) != 0 {
		t.Fatalf("probe left %d objects", len(server.objects))
	}
}

func TestStorageProbeRejectsBucketThatDeniesMissingObjects(t *testing.T) {
	store, server := newStrictS3Store(t)
	server.denyMissing = true
	err := probeStore(t.Context(), store)
	if !errors.Is(err, ErrStorageMissingObjectDenied) {
		t.Fatalf("probe error = %v, want ErrStorageMissingObjectDenied", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("probe error must not read as a missing migration: %v", err)
	}
	if len(server.objects) != 0 {
		t.Fatalf("probe left %d objects", len(server.objects))
	}
}
