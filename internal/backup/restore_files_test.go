package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallRestoreFilesRollsBackBeforeDatabaseRestore(t *testing.T) {
	source := t.TempDir()
	makeArchiveFixture(t, source)
	manifest, err := Verify(source)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	files := filepath.Join(root, "files")
	failure := errors.New("sync restore parent")
	recordDurability(t, func(path string) error {
		if path == root {
			return failure
		}
		return nil
	})
	if err := installRestoreFiles(t.Context(), source, files, manifest.Files); !errors.Is(err, failure) {
		t.Fatalf("sync error=%v", err)
	}
	if children, err := os.ReadDir(root); err != nil || len(children) != 0 {
		t.Fatalf("retained staging files=%v err=%v", children, err)
	}
	if err := os.Mkdir(files, 0700); err != nil {
		t.Fatal(err)
	}
	if err := installRestoreFiles(t.Context(), source, files, manifest.Files); err == nil {
		t.Fatal("replaced existing directory")
	}
	if _, err := os.Stat(files); err != nil {
		t.Fatalf("existing directory was removed: %v", err)
	}
}

type archiveCloseFailure struct {
	io.Reader
	err    error
	closes int
}

func (r *archiveCloseFailure) Close() error { r.closes++; return r.err }

type restoreReadRepository struct {
	Repository
	body        *archiveCloseFailure
	metadataErr error
}

func (r restoreReadRepository) Open(context.Context, string) (io.ReadCloser, error) {
	return r.body, nil
}
func (r restoreReadRepository) Get(context.Context, string) (Entry, error) {
	return Entry{}, r.metadataErr
}

func TestRestoreReleasesRepositoryReaderBeforeActivation(t *testing.T) {
	source := t.TempDir()
	makeArchiveFixture(t, source)
	var archive bytes.Buffer
	if err := Pack(t.Context(), source, &archive); err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"success", "close failure", "metadata failure"} {
		t.Run(test, func(t *testing.T) {
			body := &archiveCloseFailure{Reader: bytes.NewReader(archive.Bytes())}
			repo := restoreReadRepository{body: body}
			var want error
			switch test {
			case "close failure":
				want = errors.New("close failed")
				body.err = want
			case "metadata failure":
				want = errors.New("get failed")
				repo.metadataErr = want
			}
			activated := false
			m := &Manager{options: ManagerOptions{Directory: t.TempDir(), Repository: repo, Restore: func(context.Context, string) error {
				if body.closes != 1 {
					t.Fatalf("activation while leased, closes=%d", body.closes)
				}
				activated = true
				return nil
			}}}
			err := m.executeOperation(t.Context(), Job{Operation: "restore"})
			if !errors.Is(err, want) || body.closes != 1 || activated != (want == nil) {
				t.Fatalf("activated=%v closes=%d err=%v", activated, body.closes, err)
			}
		})
	}
}
