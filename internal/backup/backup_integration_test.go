//go:build integration

package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

func TestCreateAndRestoreDatabaseAndLocalFiles(t *testing.T) {
	ctx := context.Background()
	sourceURL := withPoolOption(t, testutil.NewDatabase(t))
	pool, err := database.Open(ctx, sourceURL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrate.New(pool, slog.New(slog.NewTextHandler(io.Discard, nil))).Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `create table app.backup_probe(value text not null); insert into app.backup_probe values ('restored')`); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	testutil.WaitForDatabaseSessionsToClose(t, sourceURL)
	sourceFiles := t.TempDir()
	if err = os.Mkdir(filepath.Join(sourceFiles, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(sourceFiles, "nested", "object.bin"), []byte("local-object"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(sourceFiles, "database.dump"), []byte("ordinary-local-file"), 0600); err != nil {
		t.Fatal(err)
	}
	extensionObject := filepath.Join(sourceFiles, "extensions", strings.Repeat("a", 64), strings.Repeat("b", 64))
	if err = os.MkdirAll(filepath.Dir(extensionObject), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(extensionObject, []byte("extension-object"), 0600); err != nil {
		t.Fatal(err)
	}
	backupDirectory := filepath.Join(t.TempDir(), "snapshot")
	if err = Create(ctx, backupDirectory, sourceURL, sourceFiles); err != nil {
		t.Fatal(err)
	}
	manifest, err := Verify(backupDirectory)
	if err != nil {
		t.Fatal(err)
	}
	foundExtension := false
	for _, file := range manifest.Files {
		if strings.HasPrefix(file.Path, "extensions/") {
			foundExtension = true
		}
	}
	if !foundExtension {
		t.Fatalf("backup omitted extension object: %#v", manifest.Files)
	}
	emptyBackupDirectory := filepath.Join(t.TempDir(), "empty-files-snapshot")
	testutil.WaitForDatabaseSessionsToClose(t, sourceURL)
	if err = Create(ctx, emptyBackupDirectory, sourceURL, t.TempDir()); err != nil {
		t.Fatalf("create with empty configured file directory: %v", err)
	}
	if manifest, verifyErr := Verify(emptyBackupDirectory); verifyErr != nil || manifest.Files == nil || len(manifest.Files) != 0 {
		t.Fatalf("empty configured file backup = %#v, %v", manifest.Files, verifyErr)
	}
	if _, err = os.Stat(filepath.Join(sourceFiles, "nested", "object.bin")); err != nil {
		t.Fatalf("create consumed source file: %v", err)
	}
	if err = Restore(ctx, backupDirectory, testutil.NewDatabase(t), ""); err == nil {
		t.Fatal("restore silently omitted local files")
	}
	conflictURL := testutil.NewDatabase(t)
	conflictConn, err := pgx.Connect(ctx, conflictURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conflictConn.Exec(ctx, `create schema app`); err != nil {
		t.Fatal(err)
	}
	if err = conflictConn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	testutil.WaitForDatabaseSessionsToClose(t, conflictURL)
	failedFiles := filepath.Join(t.TempDir(), "failed-restore-files")
	conflictCtx, cancelConflict := context.WithCancel(t.Context())
	defer cancelConflict()
	if err = restore(conflictCtx, backupDirectory, conflictURL, failedFiles, func(ctx context.Context, name string, args, env []string) error {
		err := run(ctx, name, args, env)
		cancelConflict()
		return err
	}); err == nil {
		t.Fatal("restore unexpectedly succeeded with conflicting schema")
	}
	if _, statErr := os.Stat(failedFiles); !os.IsNotExist(statErr) {
		t.Fatalf("failed restore retained installed files: %v", statErr)
	}
	targetURL := withPoolOption(t, testutil.NewDatabase(t))
	targetFiles := filepath.Join(t.TempDir(), "restored-files")
	if err = Restore(ctx, backupDirectory, targetURL, targetFiles); err != nil {
		t.Fatal(err)
	}
	conn, err := connectDatabase(ctx, targetURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var value string
	if err = conn.QueryRow(ctx, `select value from app.backup_probe`).Scan(&value); err != nil || value != "restored" {
		t.Fatalf("restored row = %q, %v", value, err)
	}
	content, err := os.ReadFile(filepath.Join(targetFiles, "nested", "object.bin"))
	if err != nil || string(content) != "local-object" {
		t.Fatalf("restored file = %q, %v", content, err)
	}
	if content, err = os.ReadFile(filepath.Join(targetFiles, "database.dump")); err != nil || string(content) != "ordinary-local-file" {
		t.Fatalf("same-name restored file = %q, %v", content, err)
	}
	if _, err = Verify(backupDirectory); err != nil {
		t.Fatalf("source backup after restore = %v", err)
	}
	t.Run("unacknowledged commit retains files", func(t *testing.T) {
		targetURL := testutil.NewDatabase(t)
		targetFiles := filepath.Join(t.TempDir(), "restored-files")
		restoreCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		missingAcknowledgment := errors.New("lost pg_restore acknowledgment")
		err := restore(restoreCtx, backupDirectory, targetURL, targetFiles, func(ctx context.Context, name string, args, env []string) error {
			if err := run(ctx, name, args, env); err != nil {
				return err
			}
			cancel()
			return missingAcknowledgment
		})
		if !errors.Is(err, missingAcknowledgment) || !strings.Contains(err.Error(), "installed files retained") {
			t.Fatalf("restore error = %v", err)
		}
		conn, err := connectDatabase(t.Context(), targetURL)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(t.Context())
		var value string
		if err := conn.QueryRow(t.Context(), `select value from app.backup_probe`).Scan(&value); err != nil || value != "restored" {
			t.Fatalf("restored row = %q, %v", value, err)
		}
		content, err := os.ReadFile(filepath.Join(targetFiles, "nested", "object.bin"))
		if err != nil || string(content) != "local-object" {
			t.Fatalf("restored file = %q, %v", content, err)
		}
	})
	t.Run("installed files are durable before pg_restore", func(t *testing.T) {
		targetURL := testutil.NewDatabase(t)
		targetFiles := filepath.Join(t.TempDir(), "restored-files")
		synced := recordDurability(t, func(string) error { return nil })
		var syncedBeforeRestore []string
		err := restore(t.Context(), backupDirectory, targetURL, targetFiles, func(ctx context.Context, name string, args, env []string) error {
			syncedBeforeRestore = append([]string(nil), *synced...)
			return run(ctx, name, args, env)
		})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range syncedBeforeRestore {
			if strings.HasPrefix(entry, "file:") && strings.HasSuffix(entry, filepath.Join("nested", "object.bin")) {
				found = true
			}
		}
		if !found {
			t.Fatalf("restored object was not synced before pg_restore: %v", syncedBeforeRestore)
		}
		if last := syncedBeforeRestore[len(syncedBeforeRestore)-1]; last != "dir:"+filepath.Dir(targetFiles) {
			t.Fatalf("installed tree parent was not synced last: %v", syncedBeforeRestore)
		}
	})
	t.Run("directory sync failure aborts before pg_restore", func(t *testing.T) {
		targetURL := testutil.NewDatabase(t)
		targetFiles := filepath.Join(t.TempDir(), "restored-files")
		failure := errors.New("injected directory sync failure")
		recordDurability(t, func(path string) error {
			if strings.HasPrefix(filepath.Base(path), ".pgbase-files-") {
				return failure
			}
			return nil
		})
		executed := false
		err := restore(t.Context(), backupDirectory, targetURL, targetFiles, func(context.Context, string, []string, []string) error {
			executed = true
			return nil
		})
		if !errors.Is(err, failure) || executed {
			t.Fatalf("restore error = %v, executed = %v", err, executed)
		}
		if _, statErr := os.Stat(targetFiles); !os.IsNotExist(statErr) {
			t.Fatalf("failed restore installed files: %v", statErr)
		}
		leftovers, globErr := filepath.Glob(filepath.Join(filepath.Dir(targetFiles), ".pgbase-files-*"))
		if globErr != nil || len(leftovers) != 0 {
			t.Fatalf("failed restore left staging: %v %v", leftovers, globErr)
		}
	})
	t.Run("create syncs the backup before publishing it", func(t *testing.T) {
		synced := recordDurability(t, func(string) error { return nil })
		testutil.WaitForDatabaseSessionsToClose(t, sourceURL)
		destination := filepath.Join(t.TempDir(), "durable-snapshot")
		if err := Create(t.Context(), destination, sourceURL, sourceFiles); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"database.dump", filepath.Join("files", "nested", "object.bin")} {
			found := false
			for _, entry := range *synced {
				if strings.HasPrefix(entry, "file:") && strings.HasSuffix(entry, suffix) {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s was not synced: %v", suffix, *synced)
			}
		}
		if last := (*synced)[len(*synced)-1]; last != "dir:"+filepath.Dir(destination) {
			t.Fatalf("backup parent was not synced last: %v", *synced)
		}
	})
}

func withPoolOption(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("pool_max_conns", "5")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}
