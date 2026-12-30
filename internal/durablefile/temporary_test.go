package durablefile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithSyncedTempClosesBeforeUseAndCleansAfterPublication(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "published")
	var staged *os.File
	err := WithSyncedTemp(dir, ".pending-", func(file *os.File) error {
		staged = file
		_, err := file.WriteString("complete")
		return err
	}, func(name string) error {
		if _, err := staged.WriteString("late"); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("temporary file still open: %v", err)
		}
		return PublishExclusive(name, dest)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(staged.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary name remains: %v", err)
	}
	if contents, err := os.ReadFile(dest); err != nil || string(contents) != "complete" {
		t.Fatalf("destination=%q err=%v", contents, err)
	}
}

func TestWithSyncedTempPreservesFailureAndCleansUp(t *testing.T) {
	for _, stage := range []string{"write", "sync", "close", "publish"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			originalSync, originalClose := syncExclusiveFile, closeExclusiveFile
			t.Cleanup(func() { syncExclusiveFile, closeExclusiveFile = originalSync, originalClose })
			expected := errors.New("injected " + stage)
			if stage == "sync" {
				syncExclusiveFile = func(*os.File) error { return expected }
			}
			if stage == "close" {
				closeExclusiveFile = func(f *os.File) error { _ = originalClose(f); return expected }
			}
			var mapped string
			used := false
			err := WithSyncedTemp(dir, ".pending-", func(file *os.File) error {
				if stage == "write" {
					return expected
				}
				return nil
			}, func(string) error { used = true; return expected }, func(failed string, err error) error { mapped = failed; return err })
			if err != expected || used != (stage == "publish") {
				t.Fatalf("used=%v err=%v", used, err)
			}
			if stage == "publish" && mapped != "" || stage != "publish" && mapped != stage {
				t.Fatalf("mapped stage=%q", mapped)
			}
			if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
				t.Fatalf("temporary files=%v err=%v", names, err)
			}
		})
	}
}

type leaseTestReader struct {
	io.Reader
	closed int
	err    error
}

func (r *leaseTestReader) Close() error { r.closed++; return r.err }

func TestReleaseOnCloseReturnsFirstCloseErrorAndReleasesOnce(t *testing.T) {
	source := &leaseTestReader{Reader: strings.NewReader("body"), err: errors.New("close failed")}
	releases := 0
	stream := ReleaseOnClose(source, func() {
		if source.closed != 1 {
			t.Errorf("release called after %d closes", source.closed)
		}
		releases++
	})
	if _, err := io.ReadAll(stream); err != nil || releases != 0 {
		t.Fatalf("failed or released before close: %v", err)
	}
	for range 2 {
		if err := stream.Close(); err != source.err {
			t.Fatalf("close error=%v", err)
		}
	}
	if releases != 1 || source.closed != 1 {
		t.Fatalf("releases=%d closes=%d", releases, source.closed)
	}
}
