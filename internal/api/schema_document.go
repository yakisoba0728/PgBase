package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/schematypes"
)

type schemaDocumentService interface {
	ExportSchema(context.Context) (schema.SchemaDocument, error)
	PreviewSchemaImport(context.Context, schema.SchemaDocument) (schema.SchemaImportPlan, error)
	ApplySchemaImport(context.Context, schema.SchemaImportIntent) (schema.SchemaImportResult, error)
	SchemaImportStatus(context.Context, uuid.UUID, uuid.UUID) (schema.SchemaImportResult, error)
	ValidateSchemaImportPlan(schema.SchemaImportPlan, func(schema.Catalog, schema.Collection, json.RawMessage) error) error
}

func schemaDocumentRoutes(dependencies Dependencies) []route {
	service, ok := dependencies.Schema.(schemaDocumentService)
	if !ok {
		return nil
	}
	handler := schemaDocumentEndpoints{service: service, hooks: dependencies.LifecycleHooks}
	return []route{
		{method: "GET", pattern: "/api/admin/schema/export", access: accessAdminSameOriginRead, response: atomicJSON(maximumCatalogResponseBytes), deadline: deadlineDefault, handler: http.HandlerFunc(handler.export)},
		{method: "GET", pattern: "/api/admin/schema/types", access: accessAdminSameOriginRead, response: atomicJSON(maximumCatalogResponseBytes), deadline: deadlineDefault, handler: http.HandlerFunc(handler.types)},
		{method: "POST", pattern: "/api/admin/schema/import/preview", access: accessAdminSession, response: atomicJSON(maximumCatalogResponseBytes), deadline: deadlineDefault, maximumRequestBytes: maximumCatalogResponseBytes, schemaDocument: true, handler: http.HandlerFunc(handler.preview)},
		{method: "POST", pattern: "/api/admin/schema/import/apply", access: accessAdminSession, response: atomicJSON(maximumCatalogResponseBytes), deadline: deadlineSchemaApply, maximumRequestBytes: maximumCatalogResponseBytes, schemaDocument: true, handler: http.HandlerFunc(handler.apply)},
		{method: "GET", pattern: "/api/admin/schema/import/operations/{id}", access: accessAdminSameOriginRead, response: atomicJSON(maximumAdminResponseBytes), deadline: deadlineDefault, handler: http.HandlerFunc(handler.status)},
	}
}

type schemaDocumentEndpoints struct {
	service schemaDocumentService
	hooks   *lifecycle.Registry
}

func (e schemaDocumentEndpoints) status(w http.ResponseWriter, r *http.Request) {
	principal, ok := AdminPrincipalFromContext(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if !ok || err != nil || id == uuid.Nil {
		writeAPIError(w, r, APIError{Status: http.StatusNotFound, Code: "not_found", Message: "Operation not found"})
		return
	}
	result, err := e.service.SchemaImportStatus(r.Context(), principal.Administrator.ID, id)
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (e schemaDocumentEndpoints) export(w http.ResponseWriter, r *http.Request) {
	document, err := e.service.ExportSchema(r.Context())
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="pgbase-schema.json"`)
	writeJSON(w, http.StatusOK, document)
}

// types renders client declarations from the same document export returns,
// as a download. lang selects ts (the default) or dart.
func (e schemaDocumentEndpoints) types(w http.ResponseWriter, r *http.Request) {
	languageName := r.URL.Query().Get("lang")
	if languageName == "" {
		languageName = string(schematypes.TypeScript)
	}
	language, err := schematypes.ParseLanguage(languageName)
	if err != nil {
		writeAPIError(w, r, APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Unsupported type language", Details: map[string][]string{"lang": {"unsupported"}}})
		return
	}
	document, err := e.service.ExportSchema(r.Context())
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	contents, err := schematypes.Generate(document, language)
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", language.ContentType())
	w.Header().Set("Content-Disposition", `attachment; filename="`+language.FileName()+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(contents)
}

func (e schemaDocumentEndpoints) preview(w http.ResponseWriter, r *http.Request) {
	var document schema.SchemaDocument
	if decodeStrictJSON(r, &document) != nil {
		writeInvalidSchemaDocument(w, r)
		return
	}
	principal, ok := AdminPrincipalFromContext(r.Context())
	if !ok {
		writeAPIError(w, r, APIError{Status: http.StatusUnauthorized, Code: "authentication_required", Message: "Administrator authentication is required"})
		return
	}
	event := &SchemaImportRequestEvent{Mode: "preview", ActorID: principal.Administrator.ID, RequestID: requestID(r.Context()), Document: document}
	finish, err := beginLifecycle(r.Context(), e.hooks, "schema.import.preview", event)
	if err != nil {
		finish(err)
		writeSchemaError(w, r, err)
		return
	}
	var plan schema.SchemaImportPlan
	err = finishLifecycle(finish, func() error {
		if err := normalizeSchemaDocumentRules(&event.Document); err != nil {
			return err
		}
		plan, err = e.service.PreviewSchemaImport(r.Context(), event.Document)
		if err == nil {
			err = e.service.ValidateSchemaImportPlan(plan, validateCollectionRules)
		}
		return err
	})
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	changes := make([]schemaPlanResponse, len(plan.Changes))
	for i, change := range plan.Changes {
		changes[i] = schemaPlanResponse{BaseVersion: change.BaseVersion, Checksum: change.Checksum, Definition: plannedCollectionDTO(change.Definition), SQL: append([]string(nil), change.Statements...)}
	}
	writeJSON(w, http.StatusOK, struct {
		BaseVersion    int64                 `json:"baseVersion"`
		Checksum       string                `json:"checksum"`
		PolicyChecksum string                `json:"policyChecksum"`
		Changes        []schemaPlanResponse  `json:"changes"`
		Document       schema.SchemaDocument `json:"document"`
	}{plan.BaseVersion, plan.Checksum, plan.PolicyChecksum, changes, plan.Document})
}

func (e schemaDocumentEndpoints) apply(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Document    schema.SchemaDocument `json:"document"`
		BaseVersion *int64                `json:"baseVersion"`
		Checksum    string                `json:"checksum"`
	}
	if decodeStrictJSON(r, &request) != nil || request.BaseVersion == nil || request.Checksum == "" {
		writeInvalidSchemaDocument(w, r)
		return
	}
	principal, ok := AdminPrincipalFromContext(r.Context())
	if !ok {
		writeAPIError(w, r, APIError{Status: http.StatusUnauthorized, Code: "authentication_required", Message: "Administrator authentication is required"})
		return
	}
	identity, identityErr := applyIdentityFrom(r)
	if identityErr != nil || !identity.guarded {
		writeInvalidSchemaDocument(w, r)
		return
	}
	event := &SchemaImportRequestEvent{Mode: "apply", ActorID: principal.Administrator.ID, RequestID: requestID(r.Context()), OperationID: identity.operationID, IdempotencyKey: identity.key, BaseVersion: *request.BaseVersion, Checksum: request.Checksum, Document: cloneSchemaDocument(request.Document)}
	finish, err := beginLifecycle(r.Context(), e.hooks, "schema.import.apply", event)
	if err != nil {
		finish(err)
		writeSchemaError(w, r, err)
		return
	}
	var result schema.SchemaImportResult
	err = finishLifecycle(finish, func() error {
		if err := normalizeSchemaDocumentRules(&request.Document); err != nil {
			return err
		}
		result, err = e.service.ApplySchemaImport(r.Context(), schema.SchemaImportIntent{Document: request.Document, BaseVersion: *request.BaseVersion, Checksum: request.Checksum, Actor: principal.Administrator.ID, OperationID: identity.operationID, IdempotencyKey: identity.key, ValidateRules: validateCollectionRules})
		event.Result = cloneSchemaImportResult(result)
		return err
	})
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func validateCollectionRules(catalog schema.Catalog, collection schema.Collection, raw json.RawMessage) error {
	rules, err := query.ParseAccessRules(raw)
	if err != nil {
		return err
	}
	return recordaccess.ValidateRules(catalog, collection, rules)
}

func normalizeSchemaDocumentRules(document *schema.SchemaDocument) error {
	for i := range document.Collections {
		item := &document.Collections[i]
		if len(item.Rules) == 0 {
			continue
		}
		rules, err := query.ParseAccessRules(item.Rules)
		if err != nil {
			return &schema.ValidationError{Details: []schema.ValidationDetail{{Field: "collections." + item.Name + ".rules", Code: "invalid"}}}
		}
		item.Rules, err = json.Marshal(rules)
		if err != nil {
			return err
		}
	}
	return nil
}

func writeInvalidSchemaDocument(w http.ResponseWriter, r *http.Request) {
	writeAPIError(w, r, APIError{Status: http.StatusBadRequest, Code: "invalid_schema_document", Message: "Invalid schema document", Details: map[string][]string{"document": {"invalid"}}})
}
