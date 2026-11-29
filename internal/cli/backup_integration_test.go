//go:build integration

package cli

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

func TestBackupRejectsPersistedS3Storage(t *testing.T) {
	ctx := context.Background()
	databaseURL := testutil.NewDatabase(t)
	pool, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close(ctx) }()
	if err := validateBackupStorage(ctx, pool, true, "/files"); err != nil {
		t.Fatalf("legacy database: %v", err)
	}
	if _, err := pool.Exec(ctx, `create schema pgbase_meta; create table pgbase_meta.file_storage_settings(singleton boolean primary key,driver text not null)`); err != nil {
		t.Fatal(err)
	}
	if err := validateBackupStorage(ctx, pool, true, "/files"); err != nil {
		t.Fatalf("uninitialized storage: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.file_storage_settings values(true,'local')`); err != nil {
		t.Fatal(err)
	}
	if err := validateBackupStorage(ctx, pool, true, "/files"); err != nil {
		t.Fatalf("local storage: %v", err)
	}
	for _, create := range []bool{false, true} {
		if err := validateBackupStorage(ctx, pool, create, ""); err != nil != create {
			t.Fatalf("local storage without files directory, create=%t: %v", create, err)
		}
	}
	if _, err := pool.Exec(ctx, `update pgbase_meta.file_storage_settings set driver='s3'`); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"create", "restore"} {
		err := runBackup(ctx, []string{operation, "--directory", t.TempDir()}, migrationEnv(databaseURL), testIO(nil, io.Discard, io.Discard))
		if err == nil || !strings.Contains(err.Error(), "backup supports only local file storage") {
			t.Fatalf("%s with persisted S3: %v", operation, err)
		}
	}
}

// A database whose files live in local storage must not silently produce a
// database-only archive because the invoking environment lacks the files
// settings (for example a one-shot container without the files volume).
func TestBackupCreateRefusesLocalStorageWithoutFilesDirectory(t *testing.T) {
	ctx := context.Background()
	databaseURL := testutil.NewDatabase(t)
	pool, err := database.Open(ctx, databaseURL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.New(pool, nil).Up(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	pool.Close()
	testutil.WaitForDatabaseSessionsToClose(t, databaseURL)
	create := func(env func(string) (string, bool)) error {
		return runBackup(ctx, []string{"create", "--directory", filepath.Join(t.TempDir(), "archive")}, env, testIO(nil, io.Discard, io.Discard))
	}
	withFiles := func(directory string) func(string) (string, bool) {
		base := migrationEnv(databaseURL)
		return func(name string) (string, bool) {
			switch name {
			case "PGBASE_FILES_DRIVER":
				return "local", true
			case "PGBASE_FILES_LOCAL_DIRECTORY":
				return directory, true
			}
			return base(name)
		}
	}

	// No settings row and no stored files: a file-less deployment backs up.
	if err := create(migrationEnv(databaseURL)); err != nil {
		t.Fatalf("file-less database: %v", err)
	}

	connection, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Exec(ctx, `insert into pgbase_meta.file_storage_settings(singleton, driver) values(true, 'local')`); err != nil {
		_ = connection.Close(ctx)
		t.Fatal(err)
	}
	_ = connection.Close(ctx)
	testutil.WaitForDatabaseSessionsToClose(t, databaseURL)
	if err := create(migrationEnv(databaseURL)); !errors.Is(err, errBackupFilesUnconfigured) {
		t.Fatalf("local storage without files settings: %v", err)
	}
	if err := create(withFiles(t.TempDir())); err != nil {
		t.Fatalf("local storage with files settings: %v", err)
	}
}
