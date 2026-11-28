package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// recordDurability replaces the sync hooks for one test and records the
// paths synced, in order.
func recordDurability(t *testing.T, fail func(string) error) *[]string {
	t.Helper()
	var synced []string
	previousFile, previousPath := syncFile, syncPath
	t.Cleanup(func() { syncFile, syncPath = previousFile, previousPath })
	syncFile = func(file *os.File) error {
		synced = append(synced, "file:"+file.Name())
		if err := fail(file.Name()); err != nil {
			return err
		}
		return file.Sync()
	}
	syncPath = func(path string) error {
		synced = append(synced, "dir:"+path)
		if err := fail(path); err != nil {
			return err
		}
		return previousPath(path)
	}
	return &synced
}

func TestCopyRegularSurfacesSyncFailure(t *testing.T) {
	failure := errors.New("injected sync failure")
	recordDurability(t, func(string) error { return failure })
	directory := t.TempDir()
	source := filepath.Join(directory, "source")
	if err := os.WriteFile(source, []byte("object"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(context.Background(), source, filepath.Join(directory, "target")); !errors.Is(err, failure) {
		t.Fatalf("copy error = %v, want sync failure", err)
	}
}

func TestCopyTreeDurablySyncsFilesThenDirectoriesDeepestFirst(t *testing.T) {
	synced := recordDurability(t, func(string) error { return nil })
	source := t.TempDir()
	for _, path := range []string{"objects/a", "objects/b", "extensions/x/y/z", "top"} {
		full := filepath.Join(source, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "staging")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	entries := []File{{Path: "extensions/x/y/z"}, {Path: "objects/a"}, {Path: "objects/b"}, {Path: "top"}}
	if err := copyTreeDurably(context.Background(), source, root, entries); err != nil {
		t.Fatal(err)
	}
	position := map[string]int{}
	for index, entry := range *synced {
		position[entry] = index
	}
	for _, entry := range entries {
		if _, ok := position["file:"+filepath.Join(root, filepath.FromSlash(entry.Path))]; !ok {
			t.Fatalf("file %s was not synced: %v", entry.Path, *synced)
		}
	}
	directories := []string{"extensions/x/y", "extensions/x", "extensions", "objects", "."}
	for _, directory := range directories {
		if _, ok := position["dir:"+filepath.Join(root, filepath.FromSlash(directory))]; !ok {
			t.Fatalf("directory %s was not synced: %v", directory, *synced)
		}
	}
	if position["dir:"+filepath.Join(root, "extensions", "x", "y")] > position["dir:"+filepath.Join(root, "extensions")] {
		t.Fatalf("parent synced before child: %v", *synced)
	}
	if last := (*synced)[len(*synced)-1]; last != "dir:"+root {
		t.Fatalf("root was not synced last: %v", *synced)
	}
}

func TestCopyTreeDurablyReportsDirectorySyncFailure(t *testing.T) {
	failure := errors.New("injected directory sync failure")
	root := filepath.Join(t.TempDir(), "staging")
	recordDurability(t, func(path string) error {
		if path == root {
			return failure
		}
		return nil
	})
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := copyTreeDurably(context.Background(), t.TempDir(), root, nil); !errors.Is(err, failure) {
		t.Fatalf("copy error = %v, want directory sync failure", err)
	}
}
