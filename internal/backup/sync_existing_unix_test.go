//go:build !windows

package backup

import (
	"os"
	"path/filepath"
	"testing"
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
