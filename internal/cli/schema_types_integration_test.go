//go:build integration

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/schematypes"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

// The command reads the same canonical document the admin export returns, so
// the generated types follow the live catalog, field order included.
func TestSchemaTypesGeneratesFromTheLiveSchema(t *testing.T) {
	ctx := context.Background()
	databaseURL := testutil.NewDatabase(t)
	prepareDoctorDatabase(t, databaseURL)
	pool, err := database.Open(ctx, databaseURL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	actor := uuid.New()
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.admins (id, email, password_hash, active, created_at, updated_at)
		values ($1, 'schema-types@example.com', 'test', true, current_timestamp, current_timestamp)`, actor); err != nil {
		t.Fatal(err)
	}
	rules := json.RawMessage(`{"list":{"op":"owner"},"view":{"op":"owner"},"create":{"op":"owner"},"update":{"op":"owner"},"delete":{"op":"owner"}}`)
	document := schema.SchemaDocument{Format: schema.SchemaDocumentFormat, Collections: []schema.SchemaDocumentCollection{
		{Name: "authors", Fields: []schema.FieldInput{{Name: "name", Type: schema.TypeText, Required: true}}, Rules: rules},
		{Name: "articles", Fields: []schema.FieldInput{
			{Name: "title", Type: schema.TypeText, Required: true},
			{Name: "price", Type: schema.TypeNumeric},
			{Name: "views", Type: schema.TypeBigInt},
			{Name: "author", Type: schema.TypeRelation, Required: true, Relation: &schema.RelationInput{TargetCollection: "authors"}},
		}, Rules: rules},
	}}
	service := schema.NewService(pool, &schema.Cache{}, nil)
	plan, err := service.PreviewSchemaImport(ctx, document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApplySchemaImport(ctx, schema.SchemaImportIntent{
		Document: document, BaseVersion: plan.BaseVersion, Checksum: plan.Checksum, Actor: actor,
		OperationID: uuid.New(), IdempotencyKey: "schema-types-cli-0001",
	}); err != nil {
		t.Fatal(err)
	}
	exported, err := service.ExportSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, err := schematypes.Generate(exported, schematypes.TypeScript)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := Execute(ctx, []string{"schema", "types", "--lang", "ts"}, migrationEnv(databaseURL), IO{Stdout: &stdout, Stderr: &stderr}); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Fatalf("CLI output differs from the exported document's types:\n%s", stdout.String())
	}
	for _, fragment := range []string{
		"export type ArticlesRecord = {", "  price: string | null;\n", "  views: string | null;\n", "  author: string | null;\n", "  author: string;\n",
		"  articles: { record: ArticlesRecord; create: ArticlesCreate };\n", "  authors: { record: AuthorsRecord; create: AuthorsCreate };\n",
	} {
		if !strings.Contains(stdout.String(), fragment) {
			t.Errorf("generated types lack %q", fragment)
		}
	}
	if strings.Index(stdout.String(), "  title: string;") > strings.Index(stdout.String(), "  price: string | null;") {
		t.Error("fields are not in their declared order")
	}

	output := filepath.Join(t.TempDir(), "pgbase_types.dart")
	stdout.Reset()
	stderr.Reset()
	if code := Execute(ctx, []string{"schema", "types", "--lang", "dart", "--out", output}, migrationEnv(databaseURL), IO{Stdout: &stdout, Stderr: &stderr}); code != 0 {
		t.Fatalf("dart exit=%d stderr=%q", code, stderr.String())
	}
	written, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != output+"\n" || !strings.Contains(string(written), "final class ArticlesRecord {") || !strings.Contains(string(written), "  final pgb.ExactDecimal? price;\n") {
		t.Fatalf("stdout=%q dart=%s", stdout.String(), written)
	}
}
