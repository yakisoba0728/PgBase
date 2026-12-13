//go:build integration

package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

type blockingRepository struct{ entered, release chan struct{} }

func (r *blockingRepository) Publish(ctx context.Context, _ Entry, _ io.Reader) error {
	close(r.entered)
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (*blockingRepository) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, ErrNotFound
}
func (*blockingRepository) List(context.Context) ([]Entry, error)      { return nil, nil }
func (*blockingRepository) Get(context.Context, string) (Entry, error) { return Entry{}, ErrNotFound }
func (*blockingRepository) Delete(context.Context, string) error       { return ErrNotFound }
func (*blockingRepository) Discard(context.Context, string) error      { return nil }

func TestCanceledLocalPublicationClearsOnlyItsOwnUnusedFence(t *testing.T) {
	ctx := t.Context()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	local := NewLocalRepository(t.TempDir())
	controller, err := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), local, StorageConfig{Driver: "local"})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		priorFence  bool
		archive     bool
		wantPending bool
	}{
		{name: "new"},
		{name: "retry", priorFence: true, wantPending: true},
		{name: "orphaned archive", archive: true, wantPending: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := uuid.NewString()
			if test.priorFence {
				if _, err := pool.Exec(ctx, `insert into pgbase_meta.backup_storage_operations(backup_id,settings_revision,status) values($1,1,'pending')`, id); err != nil {
					t.Fatal(err)
				}
			}
			if test.archive {
				if err := os.WriteFile(local.archive(id), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Cancel at the end of the copy, after the controller's INSERT but
			// before the temporary file can be published.
			upload, cancel := context.WithCancel(ctx)
			defer cancel()
			err := controller.Publish(upload, Entry{ID: id}, cancelingArchiveReader{cancel})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled upload = %v", err)
			}
			if err := controller.RecoverPending(ctx); err != nil {
				t.Fatal(err)
			}
			var total, pending int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where status='pending')
 from pgbase_meta.backup_storage_operations where backup_id=$1`, id).Scan(&total, &pending); err != nil {
				t.Fatal(err)
			}
			if total != pending || (pending == 1) != test.wantPending {
				t.Fatalf("operation rows = %d, pending = %d, want pending = %v", total, pending, test.wantPending)
			}
			if test.archive {
				if raw, err := os.ReadFile(local.archive(id)); err != nil || string(raw) != "old" {
					t.Fatalf("orphaned archive = %q, %v", raw, err)
				}
				if err := controller.Delete(ctx, id); err != nil || !local.publicationAbsent(id) {
					t.Fatalf("first delete of orphaned archive = %v", err)
				}
				if err := pool.QueryRow(ctx, `select count(*) from pgbase_meta.backup_storage_operations where backup_id=$1`, id).Scan(&total); err != nil || total != 0 {
					t.Fatalf("operation rows after first delete = %d, err = %v", total, err)
				}
			}
		})
	}
}

func TestBackupStorageControllerS3SettingsProbeAndTransitionFence(t *testing.T) {
	endpoint := os.Getenv("PGBASE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("PGBASE_TEST_S3_ENDPOINT is not set")
	}
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	controller, err := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), NewLocalRepository(t.TempDir()), StorageConfig{Driver: "local"})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "backup-controller-tests/" + uuid.NewString()
	settings, err := controller.Update(ctx, StorageUpdate{StorageConfig: StorageConfig{Driver: "s3", Bucket: "pgbase-test", Prefix: prefix, Region: "us-east-1", Endpoint: endpoint, AccessKey: "pgbase-test-access", SecretKey: "pgbase-test-secret-0123456789", UsePathStyle: true, Retention: 2}, Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if settings.SecretConfigured != true || settings.Retention != 2 {
		t.Fatalf("settings=%+v", settings)
	}
	loaded, err := controller.Settings(ctx)
	if err != nil || !loaded.SecretConfigured {
		t.Fatalf("Settings()=%+v,%v", loaded, err)
	}
	if err := controller.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, err := controller.List(ctx); err != nil || len(entries) != 0 {
		t.Fatalf("storage probe left visible archive entries=%#v err=%v", entries, err)
	}
	if _, err := controller.Update(ctx, StorageUpdate{StorageConfig: StorageConfig{Driver: "s3", Bucket: settings.Bucket, Prefix: settings.Prefix, Region: settings.Region, Endpoint: settings.Endpoint, AccessKey: settings.AccessKey, UsePathStyle: true, Retention: int(int64(2147483647) + 1)}, Revision: settings.Revision}); !errors.Is(err, ErrInvalidStorage) {
		t.Fatalf("oversized retention=%v", err)
	}
	if _, err := controller.Update(ctx, StorageUpdate{StorageConfig: StorageConfig{Driver: "s3", Bucket: settings.Bucket, Prefix: settings.Prefix, Region: settings.Region, Endpoint: settings.Endpoint, AccessKey: settings.AccessKey, UsePathStyle: true}, ClearSecret: true, Revision: settings.Revision}); !errors.Is(err, ErrInvalidStorage) {
		t.Fatalf("unpaired cleared secret=%v", err)
	}
	id := uuid.NewString()
	body := []byte("archive")
	digest := sha256.Sum256(body)
	entry := Entry{ID: id, CreatedAt: time.Now().UTC(), Size: int64(len(body)), PostgreSQLMajor: 18, SHA256: fmt.Sprintf("%x", digest[:])}
	if err := controller.Publish(ctx, entry, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	defer controller.Delete(context.Background(), id)
	reader, err := controller.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = controller.Update(blocked, StorageUpdate{StorageConfig: StorageConfig{Driver: "local"}, Revision: settings.Revision})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("update during open=%v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Update(ctx, StorageUpdate{StorageConfig: StorageConfig{Driver: "local"}, Revision: settings.Revision}); !errors.Is(err, ErrStorageConflict) {
		t.Fatalf("destination change with archive=%v", err)
	}
}

func TestLostPublishLeaseLeavesDurableFenceAgainstTransition(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	repository := &blockingRepository{entered: make(chan struct{}), release: make(chan struct{})}
	controller, err := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), repository, StorageConfig{Driver: "local"})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	published := make(chan error, 1)
	go func() { published <- controller.Publish(ctx, Entry{ID: id}, bytes.NewReader(nil)) }()
	<-repository.entered
	high := uint32(uint64(backupStorageLock) >> 32)
	low := uint32(uint64(backupStorageLock) & 0xffffffff)
	var terminated bool
	if err := pool.QueryRow(ctx, `select coalesce(bool_or(pg_terminate_backend(activity.pid)),false) from pg_locks locks join pg_stat_activity activity on activity.pid=locks.pid where locks.locktype='advisory' and locks.classid=$1 and locks.objid=$2 and activity.pid<>pg_backend_pid()`, high, low).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate lease=%t,%v", terminated, err)
	}
	settings, err := controller.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = controller.Update(ctx, StorageUpdate{StorageConfig: StorageConfig{Driver: "s3", Bucket: "other", Region: "us-east-1"}, Revision: settings.Revision})
	if !errors.Is(err, ErrStorageConflict) {
		t.Fatalf("transition after lease loss=%v", err)
	}
	recovered, err := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), repository, StorageConfig{Driver: "local"})
	if err != nil {
		t.Fatalf("restart with incomplete publication fence: %v", err)
	}
	var pending int
	if err := pool.QueryRow(ctx, `select count(*) from pgbase_meta.backup_storage_operations where backup_id=$1 and status='pending'`, id).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("restart retained pending fence=%d err=%v", pending, err)
	}
	close(repository.release)
	if err := <-published; err == nil {
		t.Fatal("publish reported success after lease loss")
	}
	if err := recovered.Delete(ctx, id); err != nil {
		t.Fatalf("explicitly discard uncertain publication: %v", err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from pgbase_meta.backup_storage_operations where backup_id=$1`, id).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("explicit discard retained fence=%d err=%v", pending, err)
	}
}

func TestConcurrentControllerRecoveryWaitsForHealthyPublisher(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	repository := &blockingRepository{entered: make(chan struct{}), release: make(chan struct{})}
	controller, err := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), repository, StorageConfig{Driver: "local"})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	published := make(chan error, 1)
	go func() { published <- controller.Publish(ctx, Entry{ID: id}, bytes.NewReader(nil)) }()
	<-repository.entered
	recoveryCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := controller.RecoverPending(recoveryCtx); err != nil {
		t.Fatalf("background recovery should skip an active publisher: %v", err)
	}
	recovered := make(chan error, 1)
	go func() {
		_, recoveryErr := NewStorageController(ctx, pool, bytes.Repeat([]byte("k"), 32), repository, StorageConfig{Driver: "local"})
		recovered <- recoveryErr
	}()
	select {
	case err := <-recovered:
		t.Fatalf("recovery did not wait for active publisher: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(repository.release)
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if err := <-recovered; err != nil {
		t.Fatal(err)
	}
	var status string
	if err := pool.QueryRow(ctx, `select status from pgbase_meta.backup_storage_operations where backup_id=$1`, id).Scan(&status); err != nil || status != "committed" {
		t.Fatalf("recovered operation status=%q err=%v", status, err)
	}
}
