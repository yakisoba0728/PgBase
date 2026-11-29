package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/schematypes"
)

type typesSchemaService struct {
	fakeSchemaService
	document  schema.SchemaDocument
	exportErr error
	exports   int
}

func (s *typesSchemaService) ExportSchema(context.Context) (schema.SchemaDocument, error) {
	s.exports++
	return s.document, s.exportErr
}
func (*typesSchemaService) PreviewSchemaImport(context.Context, schema.SchemaDocument) (schema.SchemaImportPlan, error) {
	return schema.SchemaImportPlan{}, nil
}
func (*typesSchemaService) ApplySchemaImport(context.Context, schema.SchemaImportIntent) (schema.SchemaImportResult, error) {
	return schema.SchemaImportResult{}, nil
}
func (*typesSchemaService) SchemaImportStatus(context.Context, uuid.UUID, uuid.UUID) (schema.SchemaImportResult, error) {
	return schema.SchemaImportResult{}, nil
}
func (*typesSchemaService) ValidateSchemaImportPlan(schema.SchemaImportPlan, func(schema.Catalog, schema.Collection, json.RawMessage) error) error {
	return nil
}

func kitchenSinkDocument(t *testing.T) schema.SchemaDocument {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "schematypes", "testdata", "kitchen_sink.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document schema.SchemaDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func serveSchemaTypes(t *testing.T, service *typesSchemaService, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	dependencies := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, &fakeRecordService{})
	dependencies.Schema = service
	response := httptest.NewRecorder()
	mustRouter(t, dependencies).ServeHTTP(response, request)
	return response
}

func TestSchemaTypesDownloadsGeneratedDeclarations(t *testing.T) {
	document := kitchenSinkDocument(t)
	for _, test := range []struct {
		query    string
		language schematypes.Language
		filename string
	}{
		{"", schematypes.TypeScript, "pgbase-types.ts"},
		{"?lang=ts", schematypes.TypeScript, "pgbase-types.ts"},
		{"?lang=dart", schematypes.Dart, "pgbase_types.dart"},
	} {
		t.Run(test.filename+test.query, func(t *testing.T) {
			service := &typesSchemaService{document: document}
			response := serveSchemaTypes(t, service, authenticatedRecordRequest(http.MethodGet, "/api/admin/schema/types"+test.query, "", false))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			want, err := schematypes.Generate(document, test.language)
			if err != nil {
				t.Fatal(err)
			}
			if response.Body.String() != string(want) {
				t.Fatal("body differs from the generator output")
			}
			if got := response.Header().Get("Content-Disposition"); got != `attachment; filename="`+test.filename+`"` {
				t.Fatalf("Content-Disposition=%q", got)
			}
			if got := response.Header().Get("Content-Type"); got != test.language.ContentType() {
				t.Fatalf("Content-Type=%q", got)
			}
			if service.exports != 1 {
				t.Fatalf("exports=%d", service.exports)
			}
		})
	}
}

func TestSchemaTypesRequiresAnAdministrator(t *testing.T) {
	service := &typesSchemaService{document: kitchenSinkDocument(t)}
	request := httptest.NewRequest(http.MethodGet, "/api/admin/schema/types?lang=ts", nil)
	request.Host = "admin.example.com"
	response := serveSchemaTypes(t, service, request)
	if response.Code != http.StatusUnauthorized || service.exports != 0 {
		t.Fatalf("anonymous status=%d exports=%d body=%s", response.Code, service.exports, response.Body.String())
	}

	// A user bearer token is not an administrator session.
	request = httptest.NewRequest(http.MethodGet, "/api/admin/schema/types?lang=ts", nil)
	request.Host = "admin.example.com"
	request.Header.Set("Authorization", "Bearer user-token")
	response = serveSchemaTypes(t, service, request)
	if response.Code != http.StatusUnauthorized || service.exports != 0 {
		t.Fatalf("bearer status=%d exports=%d body=%s", response.Code, service.exports, response.Body.String())
	}

	// A cross-site read of the administrator cookie is refused.
	request = authenticatedRecordRequest(http.MethodGet, "/api/admin/schema/types?lang=ts", "", false)
	request.Header.Set("Origin", "https://attacker.example")
	response = serveSchemaTypes(t, service, request)
	if response.Code != http.StatusForbidden || service.exports != 0 {
		t.Fatalf("cross-site status=%d exports=%d", response.Code, service.exports)
	}
}

func TestSchemaTypesRejectsUnknownLanguagesAndReportsExportFailures(t *testing.T) {
	service := &typesSchemaService{document: kitchenSinkDocument(t)}
	response := serveSchemaTypes(t, service, authenticatedRecordRequest(http.MethodGet, "/api/admin/schema/types?lang=go", "", false))
	if response.Code != http.StatusBadRequest || service.exports != 0 {
		t.Fatalf("status=%d exports=%d body=%s", response.Code, service.exports, response.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    string              `json:"code"`
			Details map[string][]string `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Error.Code != "invalid_request" || envelope.Error.Details["lang"][0] != "unsupported" {
		t.Fatalf("error envelope=%s err=%v", response.Body.String(), err)
	}

	service = &typesSchemaService{exportErr: errors.New("database unavailable")}
	response = serveSchemaTypes(t, service, authenticatedRecordRequest(http.MethodGet, "/api/admin/schema/types", "", false))
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Disposition") != "" {
		t.Fatalf("export failure status=%d disposition=%q", response.Code, response.Header().Get("Content-Disposition"))
	}
}
