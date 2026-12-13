package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/validation"
)

type deleteFailRepository struct {
	entry Entry
	body  []byte
}

func (r *deleteFailRepository) Publish(_ context.Context, entry Entry, body io.Reader) error {
	r.entry = entry
	r.body, _ = io.ReadAll(body)
	return nil
}
func (r *deleteFailRepository) Open(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(r.body)), nil
}
func (r *deleteFailRepository) List(context.Context) ([]Entry, error) { return []Entry{r.entry}, nil }
func (r *deleteFailRepository) Get(context.Context, string) (Entry, error) {
	return r.entry, nil
}
func (*deleteFailRepository) Delete(context.Context, string) error {
	return errors.New("delete failed")
}
func (*deleteFailRepository) Discard(context.Context, string) error { return nil }

func TestProbeRepositoryRequiresSuccessfulDelete(t *testing.T) {
	repository := &deleteFailRepository{}
	if err := probeRepository(context.Background(), repository); err == nil || err.Error() != "delete failed" {
		t.Fatalf("probe delete failure=%v", err)
	}
	if repository.entry.SHA256 == "" {
		t.Fatal("probe receipt omitted SHA-256")
	}
}

type probePublishRepository struct {
	*LocalRepository
	onPublish func(context.Context, Entry, io.Reader) error
}

func (r probePublishRepository) Publish(ctx context.Context, entry Entry, body io.Reader) error {
	return r.onPublish(ctx, entry, body)
}

func TestProbeIsInvisibleToConcurrentListingAndRetention(t *testing.T) {
	local := NewLocalRepository(t.TempDir())
	ctx := t.Context()
	first, current := uuid.NewString(), uuid.NewString()
	for i, id := range []string{first, current} {
		// A pre-existing receipt with no probe field remains a real backup.
		entry := Entry{ID: id, CreatedAt: time.Unix(int64(i), 0).UTC()}
		if err := local.Publish(ctx, entry, strings.NewReader("archive")); err != nil {
			t.Fatal(err)
		}
	}
	manager := &Manager{options: ManagerOptions{Repository: local, Retention: 2}}
	var probeID string
	r := probePublishRepository{LocalRepository: local, onPublish: func(ctx context.Context, entry Entry, body io.Reader) error {
		probeID = entry.ID
		if !validID(probeID) || entry.StorageProbe == "" || entry.StorageProbe == probeID {
			t.Fatalf("missing independent probe marker: %+v", entry)
		}
		if err := local.Publish(ctx, entry, body); err != nil {
			return err
		}
		if err := manager.prune(ctx, current); err != nil {
			return err
		}
		entries, err := manager.List(ctx)
		if err != nil || len(entries) != 2 || entries[0].ID != current || entries[1].ID != first {
			t.Fatalf("backups during probe = %+v, %v", entries, err)
		}
		return nil
	}}
	if err := probeRepository(ctx, r); err != nil || !local.publicationAbsent(probeID) {
		t.Fatalf("probe cleanup = %v", err)
	}
}

func TestLegacyProbeRequiresItsExactPayloadFingerprint(t *testing.T) {
	local := NewLocalRepository(t.TempDir())
	legacy := "pgbase-backup-storage-probe"
	ordinary := strings.Repeat("x", len(legacy))
	var backupID, oldProbeID string
	for _, body := range []string{legacy, ordinary} {
		entry := Entry{ID: uuid.NewString(), CreatedAt: time.Now().UTC(), Size: int64(len(body)), PostgreSQLMajor: 18,
			SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body))), StorageFormat: s3StorageFormat}
		if body == legacy {
			oldProbeID = entry.ID
		} else {
			backupID = entry.ID
		}
		if err := local.Publish(t.Context(), entry, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		if raw, err := os.ReadFile(local.metadata(entry.ID)); err != nil || bytes.Contains(raw, []byte("storageProbe")) {
			t.Fatalf("ordinary receipt encoding changed: %s, %v", raw, err)
		}
	}
	entries, err := local.List(t.Context())
	if err != nil || len(entries) != 1 || entries[0].ID != backupID {
		t.Fatalf("legacy listing = %+v, %v", entries, err)
	}
	if _, err := local.Get(t.Context(), oldProbeID); err != nil {
		t.Fatalf("listing removed a previous probe: %v", err)
	}
}

func TestFailedProbeOnlyRemovesObjectsFromItsOwnAttempt(t *testing.T) {
	for _, test := range []struct {
		name           string
		foreignArchive bool
		foreignReceipt bool
	}{
		{name: "archive alone"},
		{name: "receipt conflict", foreignReceipt: true},
		{name: "unpublished archive conflict", foreignArchive: true},
		{name: "archive conflict", foreignArchive: true, foreignReceipt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			local := NewLocalRepository(t.TempDir())
			var id string
			r := probePublishRepository{LocalRepository: local, onPublish: func(ctx context.Context, entry Entry, body io.Reader) error {
				id = entry.ID
				data, err := io.ReadAll(body)
				if err != nil {
					return err
				}
				if test.foreignArchive {
					data = []byte("existing")
				}
				if err := os.WriteFile(local.archive(id), data, 0600); err != nil {
					return err
				}
				if test.foreignReceipt {
					entry.StorageProbe = uuid.NewString()
					if err := local.publishArchiveEntry(ctx, entry); err != nil {
						return err
					}
				}
				return os.ErrExist
			}}
			if err := probeRepository(t.Context(), r); !errors.Is(err, os.ErrExist) {
				t.Fatalf("probe failure = %v", err)
			}
			raw, err := os.ReadFile(local.archive(id))
			if test.foreignArchive {
				if err != nil || string(raw) != "existing" {
					t.Fatalf("existing archive changed: %q, %v", raw, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("probe archive remains: %v", err)
			}
			if _, err := os.Stat(local.metadata(id)); test.foreignReceipt && err != nil || !test.foreignReceipt && !os.IsNotExist(err) {
				t.Fatalf("receipt after failed probe = %v", err)
			}
		})
	}
}

func TestBackupStorageValidationIdentifiesInvalidFields(t *testing.T) {
	for _, test := range []struct {
		config StorageConfig
		field  string
	}{
		{StorageConfig{Driver: "local", Retention: -1}, "retention"},
		{StorageConfig{Driver: "s3", Bucket: "bucket", Region: "region", Endpoint: "bad-address"}, "endpoint"},
		{StorageConfig{Driver: "s3", Bucket: "bucket", Region: "region", AccessKey: "key"}, "secretKey"},
	} {
		err := validateStorageConfig(test.config)
		var invalid *validation.Error
		if !errors.Is(err, ErrInvalidStorage) || !errors.As(err, &invalid) || invalid.Details[0].Field != test.field {
			t.Fatalf("field=%s error=%v", test.field, err)
		}
	}
}
