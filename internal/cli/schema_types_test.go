package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

const kitchenSinkSchema = "../schematypes/testdata/kitchen_sink.json"

func TestSchemaTypesRejectsInvalidUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"missing subcommand":  {"schema"},
		"unknown subcommand":  {"schema", "export"},
		"missing language":    {"schema", "types"},
		"unknown language":    {"schema", "types", "--lang", "go"},
		"unknown flag":        {"schema", "types", "--lang", "ts", "--force"},
		"empty input path":    {"schema", "types", "--lang", "ts", "--schema", ""},
		"empty output path":   {"schema", "types", "--lang", "ts", "--out="},
		"positional argument": {"schema", "types", "--lang", "ts", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := Execute(context.Background(), args, emptyEnv, IO{Stdout: io.Discard, Stderr: &stderr})
			if code != 2 || stderr.String() != "pgbase: "+schemaUsage+"\n" {
				t.Fatalf("exit=%d stderr=%q", code, stderr.String())
			}
		})
	}
}

// Without --schema the command reads the live schema, so an empty environment
// fails configuration: that proves dispatch reached the database bootstrap.
func TestSchemaTypesNeedsDatabaseConfigurationWithoutADocument(t *testing.T) {
	var stderr bytes.Buffer
	code := Execute(context.Background(), []string{"schema", "types", "--lang", "ts"}, emptyEnv, IO{Stdout: io.Discard, Stderr: &stderr})
	if code != 2 || strings.Contains(stderr.String(), "unknown command") {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
}

func TestSchemaTypesFromDocumentMatchesGoldenFiles(t *testing.T) {
	for language, golden := range map[string]string{"ts": "kitchen_sink.ts", "dart": "kitchen_sink.dart"} {
		t.Run(language, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "schematypes", "testdata", golden))
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := Execute(context.Background(), []string{"schema", "types", "--lang", language, "--schema", kitchenSinkSchema}, emptyEnv, IO{Stdout: &stdout, Stderr: &stderr})
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit=%d stderr=%q", code, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), want) {
				t.Fatalf("stdout differs from %s", golden)
			}
		})
	}
}

func TestSchemaTypesWritesTheOutputFile(t *testing.T) {
	document, err := os.ReadFile(kitchenSinkSchema)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "pgbase-types.ts")
	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), []string{"schema", "types", "--lang", "ts", "--schema", "-", "--out", output}, emptyEnv,
		IO{Stdin: bytes.NewReader(document), Stdout: &stdout, Stderr: &stderr})
	if code != 0 || stdout.String() != output+"\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	written, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "schematypes", "testdata", "kitchen_sink.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, want) {
		t.Fatal("written file differs from the golden output")
	}
}

func TestSchemaOutputPreservesExistingFileOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "기존 모델.ts")
	if err := os.WriteFile(name, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	partial := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := writeSchemaOutput(name, partial); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("write error = %v", err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "old" {
		t.Fatalf("previous output changed: %q, %v", got, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("leaked temporary file: %v, %v", entries, err)
	}
	if err := writeSchemaOutput(name, strings.NewReader("replacement")); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(name); err != nil || after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("changed file permissions: %v, %v", after, err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "replacement" {
		t.Fatalf("updated output = %q, %v", got, err)
	}
}

func TestSchemaOutputKeepsSymlinkAndUpdatesTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "model.ts")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "current.ts")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		if runtime.GOOS == "windows" {
			// Test the replacement path even on hosts without symlink privileges.
			link = target
		} else {
			t.Fatal(err)
		}
	}
	if err := writeSchemaOutput(link, strings.NewReader("export")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "export" {
		t.Fatalf("target = %q, %v", got, err)
	}
	if link != target {
		if path, err := os.Readlink(link); err != nil || path != filepath.Base(target) {
			t.Fatalf("link was replaced: %q, %v", path, err)
		}
	}
}

func TestSchemaTypesDoesNotPrintPathIntoRedirectedOutput(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "schematypes", "testdata", "kitchen_sink.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]int{"truncate": os.O_TRUNC, "append": os.O_APPEND} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "내 모델 [1].ts")
			if err := os.WriteFile(output, []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			redirect, err := os.OpenFile(output, os.O_CREATE|os.O_WRONLY|mode, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			err = runSchema(t.Context(), []string{"types", "--lang", "ts", "--schema", kitchenSinkSchema, "--out", output},
				emptyEnv, IO{Stdout: redirect})
			if err := redirect.Close(); err != nil {
				t.Fatal(err)
			}
			// Windows can prohibit replacing an open stdout handle. Never
			// fall back to a destructive in-place write in that case.
			const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
			if runtime.GOOS == "windows" && (errors.Is(err, sharingViolation) || errors.Is(err, os.ErrPermission)) {
				original := "previous"
				if mode == os.O_TRUNC {
					original = ""
				}
				if got, readErr := os.ReadFile(output); readErr != nil || string(got) != original || !strings.Contains(err.Error(), "without redirecting stdout") {
					t.Fatalf("locked output = %q, read error = %v, generation error = %v", got, readErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(output); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("redirected status line corrupted the generated file: %v", err)
			}
		})
	}
}

func TestSchemaTypesPreservesExportAndAcceptsWindowsUTF8(t *testing.T) {
	document, err := os.ReadFile(kitchenSinkSchema)
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "내 스키마 [1].json")
	data := append([]byte("\xef\xbb\xbf"), bytes.ReplaceAll(document, []byte("\n"), []byte("\r\n"))...)
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"schema", "types", "--lang", "ts", "--schema", input}
	var stdout, stderr bytes.Buffer
	if code := Execute(t.Context(), args, emptyEnv, IO{Stdout: &stdout, Stderr: &stderr}); code != 0 || stdout.Len() == 0 {
		t.Fatalf("UTF-8 export: exit=%d stderr=%q", code, stderr.String())
	}
	stdout.Reset()
	if code := Execute(t.Context(), append(args, "--out", input), emptyEnv, IO{Stdout: &stdout, Stderr: &stderr}); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--out and --schema") {
		t.Fatalf("overlapping files: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	redirect, err := os.OpenFile(input, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code := Execute(t.Context(), args, emptyEnv, IO{Stdout: redirect, Stderr: &stderr})
	if err := redirect.Close(); err != nil {
		t.Fatal(err)
	}
	if code != 2 || !strings.Contains(stderr.String(), "--out and --schema") {
		t.Fatalf("redirected stdout: exit=%d stderr=%q", code, stderr.String())
	}
	stdin, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = Execute(t.Context(), []string{"schema", "types", "--lang", "ts", "--schema", "-", "--out", input},
		emptyEnv, IO{Stdin: stdin, Stdout: &stdout, Stderr: &stderr})
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--out and --schema") {
		t.Fatalf("redirected stdin: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if got, err := os.ReadFile(input); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("schema input changed: %v", err)
	}
}

func TestSchemaTypesRejectsInvalidDocuments(t *testing.T) {
	for name, document := range map[string]string{
		"not json":                    "{",
		"invalid UTF-8 in field help": `{"format":"pgbase.schema/v1","collections":[{"name":"notes","fields":[{"name":"title","type":"text","help":"` + "\xff" + `"}],"rules":null}]}`,
		"unknown member":              `{"format":"pgbase.schema/v1","collections":[],"extra":true}`,
		"wrong format":                `{"format":"pgbase.schema/v0","collections":[]}`,
		"trailing data":               `{"format":"pgbase.schema/v1","collections":[]} {}`,
		"extra bracket":               `{"format":"pgbase.schema/v1","collections":[]}]`,
		"extra brace":                 `{"format":"pgbase.schema/v1","collections":[]}}`,
		"unknown type":                `{"format":"pgbase.schema/v1","collections":[{"name":"a","fields":[{"name":"x","type":"money","required":false,"unique":false,"indexed":false}],"userAccess":false,"rules":null}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Execute(context.Background(), []string{"schema", "types", "--lang", "ts", "--schema", "-"}, emptyEnv,
				IO{Stdin: strings.NewReader(document), Stdout: &stdout, Stderr: &stderr})
			if code != 2 || stdout.Len() != 0 || stderr.String() != "pgbase: invalid schema document\n" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
	var stderr bytes.Buffer
	code := Execute(context.Background(), []string{"schema", "types", "--lang", "ts", "--schema", filepath.Join(t.TempDir(), "missing.json")}, emptyEnv, IO{Stdout: io.Discard, Stderr: &stderr})
	if code != 2 || stderr.String() != "pgbase: invalid schema document\n" {
		t.Fatalf("missing file exit=%d stderr=%q", code, stderr.String())
	}
}
