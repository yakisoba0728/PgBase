package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const kitchenSinkSchema = "../schematypes/testdata/kitchen_sink.json"

func TestSchemaTypesRejectsInvalidUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"missing subcommand":  {"schema"},
		"unknown subcommand":  {"schema", "export"},
		"missing language":    {"schema", "types"},
		"unknown language":    {"schema", "types", "--lang", "go"},
		"unknown flag":        {"schema", "types", "--lang", "ts", "--force"},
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

func TestSchemaTypesRejectsInvalidDocuments(t *testing.T) {
	for name, document := range map[string]string{
		"not json":       "{",
		"unknown member": `{"format":"pgbase.schema/v1","collections":[],"extra":true}`,
		"wrong format":   `{"format":"pgbase.schema/v0","collections":[]}`,
		"trailing data":  `{"format":"pgbase.schema/v1","collections":[]} {}`,
		"unknown type":   `{"format":"pgbase.schema/v1","collections":[{"name":"a","fields":[{"name":"x","type":"money","required":false,"unique":false,"indexed":false}],"userAccess":false,"rules":null}]}`,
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
