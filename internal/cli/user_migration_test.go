package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestUserMigrationCreateWritesSelfEmbeddedGoFile(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "migrations")
	var stdout bytes.Buffer
	if err := runUserMigration(context.Background(), []string{"create", "add_widgets", directory}, emptyEnv, testIO(nil, &stdout, io.Discard)); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(stdout.String())
	if filepath.Dir(path) != directory {
		t.Fatalf("generated path=%q", path)
	}
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(source, []byte("//go:embed "+filepath.Base(path))) || !bytes.Contains(source, []byte("RegisterUserMigration")) {
		t.Fatalf("generated migration is not source-bound:\n%s", source)
	}
}

func TestUserMigrationDiffWritesExecutableSourceAndWarnings(t *testing.T) {
	fieldID := uuid.MustParse("0199ab10-0000-7000-8000-000000000401")
	before, err := schema.MarshalMigrationSnapshot(schema.MigrationSnapshot{Format: schema.MigrationSnapshotFormat})
	if err != nil {
		t.Fatal(err)
	}
	after, err := schema.MarshalMigrationSnapshot(schema.MigrationSnapshot{Format: schema.MigrationSnapshotFormat, Collections: []schema.MigrationSnapshotCollection{{Name: "notes", Fields: []schema.FieldInput{{ID: &fieldID, Name: "title", Type: schema.TypeText}}, Rules: []byte(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	beforePath, afterPath, directory := filepath.Join(root, "before.json"), filepath.Join(root, "after.json"), filepath.Join(root, "migrations")
	// Snapshots saved from Windows editors can have a UTF-8 BOM on either side.
	if err := os.WriteFile(beforePath, append([]byte("\xef\xbb\xbf"), before...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(afterPath, after, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := runUserMigration(context.Background(), []string{"diff", "add_notes", beforePath, afterPath, directory}, emptyEnv, testIO(nil, &stdout, &stderr)); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(strings.TrimSpace(stdout.String()))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(source, []byte("ApplyUserMigrationSnapshot")) || !strings.Contains(stderr.String(), "data-loss:") {
		t.Fatalf("source=%s warnings=%q", source, stderr.String())
	}
}

func TestMigrationDiffProtectsBothSnapshots(t *testing.T) {
	const snapshot = `{"format":"pgbase.schema-migration/v1","collections":[]}`
	for _, side := range []string{"before", "after"} {
		t.Run(side, func(t *testing.T) {
			root := t.TempDir()
			path := func(name string) string { return filepath.Join(root, name+".json") }
			for _, name := range []string{"before", "after"} {
				if err := os.WriteFile(path(name), []byte(snapshot), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(root, "migrations")
			args := []string{"migration", "diff", "add_notes", path("before"), path("after"), out}
			redirect, err := os.OpenFile(path(side), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			code := Execute(t.Context(), args, emptyEnv, testIO(nil, redirect, &stderr))
			if err := redirect.Close(); err != nil {
				t.Fatal(err)
			}
			if code != 2 || !strings.Contains(stderr.String(), "redirected into an input snapshot") {
				t.Fatalf("redirected output: exit=%d stderr=%q", code, stderr.String())
			}
			if data, err := os.ReadFile(path(side)); err != nil || string(data) != snapshot {
				t.Fatalf("changed snapshot %q: %v", data, err)
			}

			malformed := `{"format":"pgbase.schema-migration/v1","collections":[{"name":"` + "\xff" + `","rules":{}}]}`
			if err := os.WriteFile(path(side), []byte(malformed), 0o600); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			code = Execute(t.Context(), args, emptyEnv, testIO(nil, io.Discard, &stderr))
			if code != 2 || !strings.Contains(stderr.String(), side+" migration snapshot must be UTF-8") {
				t.Fatalf("invalid encoding: exit=%d stderr=%q", code, stderr.String())
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("invalid inputs created output directory: %v", err)
			}
		})
	}
}

func TestUserMigrationCommandUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"create"}, {"unknown"}, {"up", "extra"}} {
		if err := runUserMigration(context.Background(), args, emptyEnv, testIO(nil, io.Discard, io.Discard)); err == nil {
			t.Fatalf("runUserMigration(%v) succeeded", args)
		}
	}
}
