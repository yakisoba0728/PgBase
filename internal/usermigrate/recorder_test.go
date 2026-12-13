package usermigrate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestVerifyRecordedSourceDistinguishesMissingFromConflict(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "20261212000000_notes.go")
	source := []byte("package migrations\n")
	if err := verifyRecordedSource(path, source); !errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
		t.Fatalf("disappearing source must be retryable: %v", err)
	}
	if err := verifyRecordedSource(root, source); !errors.Is(err, os.ErrExist) {
		t.Fatalf("directory at source path did not conflict: %v", err)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyRecordedSource(path, source); err != nil {
		t.Fatalf("identical source rejected: %v", err)
	}
	if err := verifyRecordedSource(path, []byte("different")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("different source accepted: %v", err)
	}
}

func TestConcurrentMaterializationCleansTemporaryNames(t *testing.T) {
	recorder := &AutoRecorder{directory: filepath.Join(t.TempDir(), "기록 [local]")}
	const filename = "20261212000000_notes.go"
	const source = "package migrations\n"
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- recorder.materialize(filename, []byte(source))
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	entries, err := os.ReadDir(recorder.directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != filename {
		t.Fatalf("materialized files: %v, %v", entries, err)
	}
	if err := verifyRecordedSource(filepath.Join(recorder.directory, filename), []byte(source)); err != nil {
		t.Fatal(err)
	}
}

func TestBoundedSourceErrorIsPostgresText(t *testing.T) {
	for _, message := range []string{
		strings.Repeat("a", 1023) + "한",
		strings.Repeat("한", 400),
		"invalid\xfffilename\x00",
		"\x00\xff",
	} {
		got := boundedSourceError(errors.New(message))
		if got == "" || len(got) > 1024 || !utf8.ValidString(got) || strings.ContainsRune(got, '\x00') {
			t.Errorf("invalid stored error: bytes=%d validUTF8=%t message=%q", len(got), utf8.ValidString(got), got)
		}
	}
}
