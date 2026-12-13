package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yakisoba0728/PgBase/tests/testsupport"
)

type cancelAfterChecks struct {
	context.Context
	remaining atomic.Int32
}

func newCancelAfterChecks(count int32) *cancelAfterChecks {
	ctx := &cancelAfterChecks{Context: context.Background()}
	ctx.remaining.Store(count)
	return ctx
}

func (c *cancelAfterChecks) Err() error {
	if c.remaining.Add(-1) <= 0 {
		return context.Canceled
	}
	return nil
}

func validEmptyBackup(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "database.dump"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := `{"format":1,"createdAt":"2026-01-01T00:00:00Z","postgresqlMajor":18,"database":{"path":"database.dump","sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","size":0},"files":[]}`
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestSafeTreeRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if !testsupport.TrySymlink(t, target, filepath.Join(root, "link")) {
		t.Skip("symlink creation requires privileges on Windows")
	}
	if _, err := safeTree(context.Background(), root); err == nil {
		t.Fatal("safeTree accepted a symlink")
	}
}

func TestSafeTreeEmptyDirectoryReturnsEmptyInventory(t *testing.T) {
	items, err := safeTree(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if items == nil || len(items) != 0 {
		t.Fatalf("empty inventory = %#v", items)
	}
}

func TestCopyRegularHonorsCancelledContext(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	if err := os.WriteFile(source, make([]byte, 1024), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := copyRegular(ctx, source, target); !errors.Is(err, context.Canceled) {
		t.Fatalf("copyRegular error = %v", err)
	}
}

func TestVerifyContextPropagatesCancellationWhileHashing(t *testing.T) {
	// Checks occur at entry, before the manifest item, and in checksum's reader.
	ctx := newCancelAfterChecks(3)
	if _, err := VerifyContext(ctx, validEmptyBackup(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyContext error = %v", err)
	}
}

func TestVerifyContextPropagatesCancellationWhileWalkingInventory(t *testing.T) {
	// Let the empty database hash complete, then cancel in safeTree's walk.
	ctx := newCancelAfterChecks(4)
	if _, err := VerifyContext(ctx, validEmptyBackup(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyContext error = %v", err)
	}
}

func TestCommandEnvironmentDropsInheritedLibpqOverrides(t *testing.T) {
	t.Setenv("PGOPTIONS", "-c search_path=attacker")
	t.Setenv("PGSERVICE", "unexpected")
	t.Setenv("PGPASSWORD", "inherited-secret")
	command, err := commandEnvironment("postgres://expected:explicit-secret@localhost:5432/expected?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer command.cleanup()
	for _, entry := range command.env {
		if strings.HasPrefix(entry, "PGOPTIONS=") || strings.HasPrefix(entry, "PGSERVICE=") || strings.Contains(entry, "inherited-secret") || strings.Contains(entry, "explicit-secret") {
			t.Fatalf("unsafe inherited or plaintext credential environment: %q", entry)
		}
	}
}

func TestCommandEnvironmentMatchesPlatformVariableCasing(t *testing.T) {
	t.Setenv("PgService", "mixed-case-service")
	command, err := commandEnvironment("postgres://user@localhost/database")
	if err != nil {
		t.Fatal(err)
	}
	defer command.cleanup()
	found := false
	for _, item := range command.env {
		key, value, _ := strings.Cut(item, "=")
		if strings.EqualFold(key, "PGSERVICE") && value == "mixed-case-service" {
			found = true
		}
	}
	if want := runtime.GOOS != "windows"; found != want {
		t.Fatalf("inherited PgService on %s = %v, want %v", runtime.GOOS, found, want)
	}
}

func commandEnvironmentValue(t *testing.T, databaseURL, key string) (string, bool) {
	t.Helper()
	command, err := commandEnvironment(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer command.cleanup()
	value, found := "", false
	for _, entry := range command.env {
		if name, entryValue, _ := strings.Cut(entry, "="); name == key {
			value, found = entryValue, true
		}
	}
	return value, found
}

// serve (pgx) verifies a remote verify-full server against the system trust
// store when the URL has no sslrootcert; pg_dump/pg_restore must do the same.
func TestCommandEnvironmentTrustsSameRootsAsServeForVerifyingModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	certDir := filepath.Join(home, ".postgresql")
	if runtime.GOOS == "windows" {
		appData := t.TempDir()
		t.Setenv("USERPROFILE", home)
		t.Setenv("APPDATA", appData)
		certDir = filepath.Join(appData, "postgresql")
	}
	t.Setenv("PGSSLROOTCERT", "")
	if value, _ := commandEnvironmentValue(t, "postgres://u:p@db.example/x?sslmode=verify-full", "PGSSLROOTCERT"); value != "system" {
		t.Fatalf("verify-full PGSSLROOTCERT = %q, want system", value)
	}
	// libpq 16+ rejects sslrootcert=system with any sslmode but verify-full
	// (`weak sslmode "verify-ca" may not be used with sslrootcert=system`), so
	// verify-ca keeps libpq's own root.crt default.
	if value, found := commandEnvironmentValue(t, "postgres://u:p@localhost/x?sslmode=verify-ca", "PGSSLROOTCERT"); found {
		t.Fatalf("verify-ca set PGSSLROOTCERT = %q", value)
	}
	for _, mode := range []string{"verify-full", "verify-ca"} {
		if value, _ := commandEnvironmentValue(t, "postgres://u:p@localhost/x?sslmode="+mode+"&sslrootcert=/tls/ca.pem", "PGSSLROOTCERT"); value != "/tls/ca.pem" {
			t.Fatalf("%s explicit sslrootcert = %q", mode, value)
		}
	}
	for _, mode := range []string{"disable", "require", "prefer"} {
		if value, found := commandEnvironmentValue(t, "postgres://u:p@localhost/x?sslmode="+mode, "PGSSLROOTCERT"); found {
			t.Fatalf("%s set PGSSLROOTCERT = %q", mode, value)
		}
	}
	if value, found := commandEnvironmentValue(t, "postgres://u:p@localhost/x", "PGSSLROOTCERT"); found {
		t.Fatalf("missing sslmode set PGSSLROOTCERT = %q", value)
	}

	// pgx honors an inherited PGSSLROOTCERT, so the tools must too.
	t.Setenv("PGSSLROOTCERT", "/etc/pgbase/ca.pem")
	for _, mode := range []string{"verify-full", "verify-ca"} {
		if value, _ := commandEnvironmentValue(t, "postgres://u:p@localhost/x?sslmode="+mode, "PGSSLROOTCERT"); value != "/etc/pgbase/ca.pem" {
			t.Fatalf("%s inherited PGSSLROOTCERT = %q", mode, value)
		}
	}
	t.Setenv("PGSSLROOTCERT", "")

	// Both pgx and libpq use the platform's default certificate directory.
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "root.crt"), []byte("ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	if value, found := commandEnvironmentValue(t, "postgres://u:p@db.example/x?sslmode=verify-full", "PGSSLROOTCERT"); found {
		t.Fatalf("default root.crt overridden by PGSSLROOTCERT = %q", value)
	}
}

func TestCommandEnvironmentRejectsConnectionIdentityQueryOverrides(t *testing.T) {
	for _, parameter := range []string{"host=localhost", "hostaddr=127.0.0.1", "port=5433", "user=other", "password=other", "dbname=other", "database=other", "service=other", "servicefile=other"} {
		_, err := commandEnvironment("postgres://expected:credential@localhost:5432/expected?sslmode=disable&" + parameter)
		if err == nil || !strings.Contains(err.Error(), "authority and path") {
			t.Fatalf("identity override %q error = %v", parameter, err)
		}
	}
}

func TestCleanRelativeRejectsTraversalAndNonCanonicalPaths(t *testing.T) {
	for _, value := range []string{"", ".", "../secret", "a/../secret", "/absolute", `windows\path`} {
		if _, err := cleanRelative(value); err == nil {
			t.Fatalf("cleanRelative(%q) succeeded", value)
		}
	}
	if value, err := cleanRelative("nested/object.bin"); err != nil || filepath.ToSlash(value) != "nested/object.bin" {
		t.Fatalf("valid path = %q, %v", value, err)
	}
}

// A receipt that disappears between the directory scan and the read (pruning
// after a finished backup) must not fail the whole listing.
func TestLocalRepositoryListSkipsReceiptRemovedDuringScan(t *testing.T) {
	directory := t.TempDir()
	repository := NewLocalRepository(directory)
	kept := "6f1c2a8e-0d4b-4c7e-9a51-3b2f7e8d9c10"
	if err := repository.Publish(context.Background(), Entry{ID: kept}, strings.NewReader("archive")); err != nil {
		t.Fatal(err)
	}
	// Model the paths returned by ReadDir before pruning, with a missing receipt
	// first so an early return would also lose the remaining backup.
	pruned := "1b0e4d2c-5a7f-4e18-8c3d-1f6a2b9e7d40"
	entries, err := repository.readReceipts(t.Context(), []string{repository.metadata(pruned), repository.metadata(kept)})
	if err != nil || len(entries) != 1 || entries[0].ID != kept {
		t.Fatalf("entries=%#v err=%v", entries, err)
	}
}
