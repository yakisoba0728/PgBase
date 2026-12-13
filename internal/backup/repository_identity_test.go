package backup

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type identityRepository string

func (r identityRepository) RepositoryIdentity() string                    { return string(r) }
func (identityRepository) Publish(context.Context, Entry, io.Reader) error { return nil }
func (identityRepository) Open(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}
func (identityRepository) List(context.Context) ([]Entry, error)      { return nil, nil }
func (identityRepository) Get(context.Context, string) (Entry, error) { return Entry{}, ErrNotFound }
func (identityRepository) Delete(context.Context, string) error       { return nil }

func TestRepositoryIdentityPreventsNamespaceChange(t *testing.T) {
	directory := t.TempDir()
	if err := ensureRepositoryIdentity(directory, identityRepository("s3:first")); err != nil {
		t.Fatal(err)
	}
	if err := ensureRepositoryIdentity(directory, identityRepository("s3:first")); err != nil {
		t.Fatal(err)
	}
	if err := ensureRepositoryIdentity(directory, identityRepository("s3:second")); err == nil {
		t.Fatal("repository namespace change accepted")
	}
}

func TestRepositoryIdentityRechecksConcurrentInitializerWithFirstJob(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "repository.json")
	want := repositoryIdentity{Identity: "s3:first"}
	if err := want.check(path); !os.IsNotExist(err) {
		t.Fatalf("initial lookup = %v", err)
	}
	// Another initializer completes and starts a job before the first
	// caller scans for legacy receipts.
	if err := ensureRepositoryIdentity(directory, identityRepository(want.Identity)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "first.job.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := want.initialize(path); err != nil {
		t.Fatalf("same repository rejected: %v", err)
	}
	other := repositoryIdentity{Identity: "s3:second"}
	if err := other.initialize(path); err == nil {
		t.Fatal("accepted a different concurrent initializer")
	}
	if err := want.check(path); err != nil {
		t.Fatalf("winning identity changed: %v", err)
	}
}

func TestRepositoryIdentityChecksExistingJobsInLiteralDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "legacy[local]")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "previous.job.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureRepositoryIdentity(directory, identityRepository("s3:new")); err == nil {
		t.Fatal("changed a workspace with existing jobs to a different repository")
	}
	if _, err := os.Stat(filepath.Join(directory, "repository.json")); !os.IsNotExist(err) {
		t.Fatalf("rejected identity was published: %v", err)
	}
}
