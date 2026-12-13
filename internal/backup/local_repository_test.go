package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBackupWorkspaceUsesLiteralDirectoryNames(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "backups[1]")
	other := filepath.Join(root, "backups1")
	id := uuid.NewString()
	for _, dir := range []string{directory, other} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		archiveID := id
		if dir == other {
			archiveID = uuid.NewString()
		}
		if err := NewLocalRepository(dir).Publish(t.Context(), Entry{ID: archiveID}, strings.NewReader("backup")); err != nil {
			t.Fatal(err)
		}
	}
	jobID := uuid.NewString()
	if err := writeReceipt(filepath.Join(directory, jobID+".job.json"), Job{ID: jobID, Status: "running"}, DurableRename); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerOptions{
		Directory: directory,
		Create:    func(context.Context, string) error { return nil },
		Restore:   func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	job, err := manager.Job(t.Context(), jobID)
	if err != nil || job.Status != "failed" || job.Phase != "interrupted" {
		t.Fatalf("recovered job = %+v, err = %v", job, err)
	}
	entries, err := manager.List(t.Context())
	if err != nil || len(entries) != 1 || entries[0].ID != id {
		t.Fatalf("listed backups = %+v, err = %v", entries, err)
	}
}

func TestLocalRepositoryListReportsUnreadableWorkspace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLocalRepository(path).List(t.Context()); err == nil {
		t.Fatal("unreadable workspace reported as an empty repository")
	}
}

func TestLocalRepositoryCancellationKeepsPublishedBackup(t *testing.T) {
	repository := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	if err := repository.Publish(t.Context(), Entry{ID: id}, strings.NewReader("archive")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := repository.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("list after cancellation = %v", err)
	}
	if err := repository.Delete(ctx, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("delete after cancellation = %v", err)
	}
	if err := repository.Discard(ctx, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("discard after cancellation = %v", err)
	}
	if _, err := repository.Get(t.Context(), id); err != nil {
		t.Fatalf("canceled cleanup removed backup: %v", err)
	}
}

func TestLocalArchiveLinkRejectionRequiresDefiniteFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"denied", &os.LinkError{Op: "link", Err: os.ErrPermission}, true},
		{"unsupported", &os.LinkError{Op: "link", Err: errors.ErrUnsupported}, true},
		{"out of space", &os.LinkError{Op: "link", Err: syscall.ENOSPC}, true},
		{"other writer", &os.LinkError{Op: "link", Err: os.ErrExist}, false},
		{"ambiguous link", &os.LinkError{Op: "link", Err: syscall.EIO}, false},
		{"multiple failures", errors.Join(&os.LinkError{Op: "link", Err: syscall.ENOSPC}, syscall.EIO), false},
		{"move", &os.LinkError{Op: "rename", Err: os.ErrPermission}, false},
		{"directory sync", &os.PathError{Op: "sync", Err: syscall.ENOSPC}, false},
		{"success", nil, false},
	} {
		if got := archiveLinkRejected(test.err); got != test.want {
			t.Errorf("%s: rejected = %v, want %v", test.name, got, test.want)
		}
	}
}

func TestLocalDeleteRemovesArchiveWithoutReceiptOnce(t *testing.T) {
	r := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	if err := os.WriteFile(r.archive(id), []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(t.Context(), id); err != nil || !r.publicationAbsent(id) {
		t.Fatalf("delete archive without receipt: %v", err)
	}
	if err := r.Delete(t.Context(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestLocalDeleteReportsReceiptRemovalFailure(t *testing.T) {
	r := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	if err := os.WriteFile(r.archive(id), []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.metadata(id), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.metadata(id), "busy"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(t.Context(), id); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("failed receipt removal treated as absence: %v", err)
	}
}

func TestLocalPublicationAbsenceRequiresAWorkspaceAndBothNamesMissing(t *testing.T) {
	r := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	for _, path := range []string{r.archive(id), r.metadata(id)} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if r.publicationAbsent(id) {
			t.Fatalf("publication reported absent with %s present", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if !r.publicationAbsent(id) {
		t.Fatal("unused archive and receipt names were not recognized")
	}
	missing := NewLocalRepository(filepath.Join(r.directory, "missing"))
	if missing.publicationAbsent(id) {
		t.Fatal("unavailable workspace accepted as proof of absence")
	}
}

func TestLocalRepositoryDoesNotCountDirectoryAsArchive(t *testing.T) {
	repository := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	if err := os.Mkdir(repository.archive(id), 0700); err != nil {
		t.Fatal(err)
	}
	if err := repository.publishArchiveEntry(t.Context(), Entry{ID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.List(t.Context()); !errors.Is(err, ErrInvalidStorage) {
		t.Fatalf("list with invalid archive = %v", err)
	}
}

func TestLocalRepositoryReceiptHasOnePublisher(t *testing.T) {
	repository := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	if err := os.WriteFile(repository.archive(id), []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		size int64
		err  error
	}
	const publishers = 4
	results := make(chan result, publishers)
	start := make(chan struct{})
	ctx := t.Context()
	for i := range publishers {
		go func() {
			<-start
			entry := Entry{ID: id, Size: int64(i + 1)}
			results <- result{entry.Size, repository.publishArchiveEntry(ctx, entry)}
		}()
	}
	close(start)
	var winner int64
	for range publishers {
		r := <-results
		if r.err == nil {
			if winner != 0 {
				t.Errorf("multiple receipt publishers succeeded: %d, %d", winner, r.size)
			}
			winner = r.size
		} else if !errors.Is(r.err, os.ErrExist) {
			t.Errorf("unexpected receipt publication error: %v", r.err)
		}
	}
	if got, err := repository.Get(ctx, id); err != nil || winner == 0 || got.Size != winner {
		t.Fatalf("receipt = %+v, err = %v, winner = %d", got, err, winner)
	}
}

func TestLocalRepositoryDiscardCanRetryFailedArchiveRemoval(t *testing.T) {
	repository := NewLocalRepository(t.TempDir())
	id := uuid.NewString()
	// A non-empty directory models a failed removal on every platform.
	if err := os.Mkdir(repository.archive(id), 0700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(repository.archive(id), "busy")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repository.metadata(id), []byte("receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := repository.Discard(t.Context(), id); err == nil {
		t.Fatal("discard concealed a failed archive removal")
	}
	if raw, err := os.ReadFile(repository.metadata(id)); err != nil || string(raw) != "receipt" {
		t.Fatalf("receipt lost on failed cleanup: %q, %v", raw, err)
	}
	if err := os.RemoveAll(repository.archive(id)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repository.Discard(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(repository.metadata(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receipt remains after retry: %v", err)
	}
}

func TestLocalRepositoryPublishPreservesExistingBackup(t *testing.T) {
	directory := t.TempDir()
	repository := NewLocalRepository(directory)
	entry := Entry{ID: uuid.NewString(), CreatedAt: time.Now().UTC(), Size: 8}
	if err := repository.Publish(context.Background(), entry, strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	replacement := entry
	replacement.Size = 11
	if err := repository.Publish(context.Background(), replacement, strings.NewReader("replacement")); err == nil {
		t.Fatal("immutable backup was replaced")
	}
	reader, err := repository.Open(context.Background(), entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err != nil || closeErr != nil || string(contents) != "original" {
		t.Fatalf("archive=%q read=%v close=%v", contents, err, closeErr)
	}
	if got, err := repository.Get(context.Background(), entry.ID); err != nil || got.Size != entry.Size {
		t.Fatalf("receipt=%#v err=%v", got, err)
	}
	if err := os.Remove(repository.metadata(entry.ID)); err != nil {
		t.Fatal(err)
	}
	if err := repository.Publish(context.Background(), replacement, strings.NewReader("replacement")); err == nil {
		t.Fatal("orphaned archive was replaced")
	}
	if raw, err := os.ReadFile(repository.archive(entry.ID)); err != nil || string(raw) != "original" {
		t.Fatalf("orphaned archive=%q err=%v", raw, err)
	}
	if _, err := os.Lstat(repository.metadata(entry.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement receipt attached to another writer's archive: %v", err)
	}
}

func TestLocalRepositoryPublishPreservesOrphanedReceipt(t *testing.T) {
	directory := t.TempDir()
	repository := NewLocalRepository(directory)
	id := uuid.NewString()
	path := filepath.Join(directory, id+".json")
	if err := os.WriteFile(path, []byte("existing receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := repository.Publish(context.Background(), Entry{ID: id}, strings.NewReader("archive")); err == nil {
		t.Fatal("orphaned receipt was replaced")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "existing receipt" {
		t.Fatalf("receipt=%q err=%v", raw, err)
	}
	if _, err := os.Stat(repository.archive(id)); !os.IsNotExist(err) {
		t.Fatalf("archive published despite existing receipt: %v", err)
	}
}

type cancelingArchiveReader struct{ cancel context.CancelFunc }

func (r cancelingArchiveReader) Read(buffer []byte) (int, error) {
	r.cancel()
	return copy(buffer, "partial"), io.EOF
}

func TestLocalRepositoryPublishStopsOnCancellation(t *testing.T) {
	repository := NewLocalRepository(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := uuid.NewString()
	if err := repository.Publish(ctx, Entry{ID: id}, cancelingArchiveReader{cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("publish after cancellation=%v", err)
	}
	if _, err := repository.Get(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("canceled archive was published: %v", err)
	}
}

func TestLocalRepositoryRejectsInvalidPublicationAndDiscardIDs(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "repository")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	repository := NewLocalRepository(directory)
	path := filepath.Join(root, "outside.tar.gz")
	if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := repository.Publish(context.Background(), Entry{ID: "../outside"}, strings.NewReader("replacement")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid publication=%v", err)
	}
	if err := repository.Discard(context.Background(), "../outside"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid discard=%v", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "untouched" {
		t.Fatalf("outside archive=%q err=%v", raw, err)
	}
}
