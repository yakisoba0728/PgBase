//go:build !windows

package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// pg_dump can leave its output read-only (or owned by another user with only
// read access), so syncing it before checksumming must not require write access.
func TestSyncExistingFileAcceptsReadOnlyFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database.dump")
	if err := os.WriteFile(path, []byte("dump"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := syncExistingFile(path); err != nil {
		t.Fatalf("sync read-only dump: %v", err)
	}
}

func TestLinkedLocalBackupGetsReceiptDespiteDirectorySyncFailure(t *testing.T) {
	dir := t.TempDir()
	repository := NewLocalRepository(dir)
	entry := Entry{ID: uuid.NewString(), Size: 7}
	temporary := filepath.Join(dir, ".archive-staged")
	if err := os.WriteFile(temporary, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	// Model the exact state left by PublishExclusive when only fsync fails.
	if err := os.Link(temporary, repository.archive(entry.ID)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	failure := errors.New("injected directory sync failure")
	if err := repository.finishArchive(ctx, entry, temporary, failure); !errors.Is(err, failure) {
		t.Fatalf("lost original publication error: %v", err)
	}
	// A second writer must not overwrite the receipt, and both failures
	// must still be observable to the caller.
	conflicting := entry
	conflicting.Size++
	if err := repository.finishArchive(ctx, conflicting, temporary, failure); !errors.Is(err, failure) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected both directory sync and receipt conflict errors: %v", err)
	}
	if err := os.Remove(temporary); err != nil {
		t.Fatal(err)
	}
	items, err := repository.List(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != entry.ID || items[0].Size != entry.Size {
		t.Fatalf("linked archive not listed: %+v, %v", items, err)
	}
}

func TestProbeCleansLinkedArchiveAndReceiptAfterDirectorySyncFailure(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failure := errors.New("injected directory sync failure")
	var id string
	r := probePublishRepository{LocalRepository: local, onPublish: func(ctx context.Context, entry Entry, body io.Reader) error {
		id = entry.ID
		raw, err := io.ReadAll(body)
		if err != nil {
			return err
		}
		temporary := filepath.Join(dir, ".archive-staged")
		if err := os.WriteFile(temporary, raw, 0600); err != nil {
			return err
		}
		defer os.Remove(temporary)
		if err := os.Link(temporary, local.archive(id)); err != nil {
			return err
		}
		cancel()
		err = local.finishArchive(ctx, entry, temporary, failure)
		if _, getErr := local.Get(t.Context(), id); getErr != nil {
			t.Fatalf("expected a linked pair before cleanup: %v", getErr)
		}
		return err
	}}
	if err := probeRepository(ctx, r); !errors.Is(err, failure) {
		t.Fatalf("original publication failure = %v", err)
	}
	if !local.publicationAbsent(id) {
		t.Fatal("failed probe left an archive or receipt")
	}
}
