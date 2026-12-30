package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type SchemaService interface {
	Preview(context.Context, schema.Change) (schema.Plan, error)
	Catalog(context.Context) (schema.Catalog, error)
	// One Apply serves both wire shapes, because the difference between them is
	// the intent, not the operation. A guarded client sends an operation
	// identity and gets a durable receipt it can read back after a dropped
	// response; a headerless one sends schema.LegacyApply, whose preflight is
	// what keeps the error ordering and bodies that wire has always had.
	Apply(context.Context, schema.ApplyIntent) (schema.ApplyResult, error)
	OperationStatus(context.Context, schema.OperationRef) (schema.OperationReceipt, error)
	ListOperations(context.Context, schema.OperationQuery) (schema.OperationPage, error)
}

type schemaEndpoints struct {
	service SchemaService
	records RecordService
	hooks   *lifecycle.Registry
}

func (e schemaEndpoints) scaffolds(w http.ResponseWriter, r *http.Request) {
	provider, ok := e.service.(interface {
		Scaffolds() schema.CollectionScaffolds
	})
	if !ok {
		writeSchemaError(w, r, errors.New("schema scaffolds are unavailable"))
		return
	}
	writeJSON(w, http.StatusOK, provider.Scaffolds())
}

func (e schemaEndpoints) truncate(w http.ResponseWriter, r *http.Request) {
	service, ok := e.records.(interface {
		Truncate(context.Context, recordops.TruncateRequest) (recordops.TruncateResult, error)
	})
	if !ok {
		writeSchemaError(w, r, errors.New("record truncate is unavailable"))
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if decodeStrictJSON(r, &request) != nil || request.Name == "" || request.Name != r.PathValue("collection") {
		writeAPIError(w, r, APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Exact collection name confirmation is required"})
		return
	}
	principal, ok := AdminPrincipalFromContext(r.Context())
	if !ok {
		writeAPIError(w, r, APIError{Status: http.StatusUnauthorized, Code: "authentication_required", Message: "Administrator authentication is required"})
		return
	}
	result, err := service.Truncate(r.Context(), recordops.TruncateRequest{Principal: recordops.Principal{Kind: recordops.PrincipalAdministrator, ID: principal.Administrator.ID}, RequestID: requestID(r.Context()), Collection: request.Name})
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (e schemaEndpoints) beginRequest(r *http.Request, operation, name string) (*CollectionRequestEvent, func(error), error) {
	event := &CollectionRequestEvent{Operation: operation, Name: name, RequestID: requestID(r.Context())}
	if principal, ok := AdminPrincipalFromContext(r.Context()); ok {
		event.ActorID = principal.Administrator.ID
	}
	finish, err := beginLifecycle(r.Context(), e.hooks, "collection.request."+operation, event)
	return event, finish, err
}

type collectionChangeRequest struct {
	Operation         string                 `json:"operation"`
	Name              string                 `json:"name"`
	CollectionID      *uuid.UUID             `json:"collectionId,omitempty"`
	CompatibilityName *string                `json:"compatibilityName,omitempty"`
	Type              *schema.CollectionType `json:"type,omitempty"`
	System            *bool                  `json:"system,omitempty"`
	ValidationMode    *schema.ValidationMode `json:"validationMode,omitempty"`
	RecordID          *schema.RecordIDPolicy `json:"recordId,omitempty"`
	// Fields is a pointer so an update can distinguish an omitted key (which
	// would otherwise silently drop every column) from an explicit empty list.
	Fields      *[]schema.FieldInput `json:"fields"`
	Indexes     *[]schema.IndexInput `json:"indexes"`
	View        *schema.ViewInput    `json:"view,omitempty"`
	ViewQuery   *string              `json:"viewQuery,omitempty"`
	Checksum    string               `json:"checksum"`
	BaseVersion *int64               `json:"baseVersion"`
}

func (e schemaEndpoints) plan(w http.ResponseWriter, r *http.Request) {
	var request collectionChangeRequest
	if err := decodeStrictJSON(r, &request); err != nil {
		writeInvalidRequest(w, r)
		return
	}
	if e.service == nil {
		writeSchemaError(w, r, errors.New("schema service is unavailable"))
		return
	}
	change, ok := request.change()
	if !ok {
		writeInvalidRequest(w, r)
		return
	}
	plan, err := e.service.Preview(r.Context(), change)
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schemaPlanResponse{
		BaseVersion: plan.BaseVersion,
		Checksum:    plan.Checksum,
		Definition:  plannedCollectionDTO(plan.Definition),
		SQL:         append([]string{}, plan.Statements...),
	})
}

func (r collectionChangeRequest) fieldInputs() []schema.FieldInput {
	if r.Fields == nil {
		return nil
	}
	return *r.Fields
}

func (r collectionChangeRequest) resolvedView() (*schema.ViewInput, bool) {
	if r.View != nil && r.ViewQuery != nil {
		return nil, false
	}
	if r.ViewQuery != nil {
		return &schema.ViewInput{SQL: *r.ViewQuery}, true
	}
	return r.View, true
}

func (e schemaEndpoints) apply(w http.ResponseWriter, r *http.Request) {
	var request collectionChangeRequest
	if err := decodeStrictJSON(r, &request); err != nil || request.BaseVersion == nil {
		writeInvalidRequest(w, r)
		return
	}
	principal, ok := AdminPrincipalFromContext(r.Context())
	if !ok {
		writeAPIError(w, r, APIError{Status: http.StatusUnauthorized, Code: "authentication_required", Message: "Administrator authentication is required"})
		return
	}
	if e.service == nil {
		writeSchemaError(w, r, errors.New("schema service is unavailable"))
		return
	}
	_, finish, hookErr := e.beginRequest(r, request.Operation, request.Name)
	if hookErr != nil {
		finish(hookErr)
		writeSchemaError(w, r, hookErr)
		return
	}
	tracked := &statusWriter{ResponseWriter: w}
	w = tracked
	defer func() {
		if recovered := recover(); recovered != nil {
			finish(errors.New("collection request panicked"))
			panic(recovered)
		}
		if tracked.status >= 400 {
			finish(errors.New("collection request failed"))
		} else {
			finish(nil)
		}
	}()
	identity, err := applyIdentityFrom(r)
	if err != nil {
		writeInvalidRequest(w, r)
		return
	}
	actor := principal.Administrator.ID
	if !identity.guarded {
		// A headerless apply has no operation identity to recover after a
		// dropped response. Advertise this even on an invalid change.
		w.Header().Set("PgBase-Compatibility", schemaApplyUnguardedCompatibility)
	}
	intent, ok := request.applyIntent(actor, identity)
	if !ok {
		writeInvalidRequest(w, r)
		return
	}
	if identity.guarded {
		w.Header().Set(operationIDHeader, identity.operationID.String())
	}
	result, err := e.service.Apply(r.Context(), intent)
	if err != nil {
		if identity.guarded {
			e.writeGuardedApplyError(w, r, actor, identity, result.Receipt, err)
		} else {
			writeSchemaError(w, r, err)
		}
		return
	}
	writeCollectionApplyResult(w, request, identity, result)
}

func writeCollectionApplyResult(w http.ResponseWriter, request collectionChangeRequest, identity applyIdentity, result schema.ApplyResult) {
	// The headerless contract derives its status from the requested operation.
	deleted := request.Operation == "delete"
	if identity.guarded {
		w.Header().Set("Idempotency-Replayed", strconv.FormatBool(result.Replayed))
		if result.Replayed {
			// Only the receipt was persisted. Do not rebuild a collection from
			// a catalog that could have changed since the original operation.
			receipt := result.Receipt
			writeJSON(w, http.StatusOK, schemaOperationOutcome{
				OperationID: identity.operationID, Status: receipt.Status,
				StatusURL: operationStatusURL(identity.operationID), Receipt: &receipt,
			})
			return
		}
		deleted = result.Deleted
	}
	switch {
	case deleted:
		writeJSON(w, http.StatusOK, collectionDeleteResponse{Name: request.Name, Deleted: true})
	case request.Operation == "create":
		writeJSON(w, http.StatusCreated, collectionDTO(result.Collection))
	default:
		writeJSON(w, http.StatusOK, collectionDTO(result.Collection))
	}
}

// Preview and both apply paths must agree on omission. A rename by id
// preserves the fields, whereas an explicit empty list removes all of them.
func (c collectionChangeRequest) change() (schema.Change, bool) {
	view, valid := c.resolvedView()
	if !valid {
		return schema.Change{}, false
	}
	switch c.Operation {
	case "create":
		indexes := []schema.IndexInput(nil)
		if c.Indexes != nil {
			indexes = *c.Indexes
		}
		input := schema.CreateCollectionInput{Name: c.Name, RecordID: c.RecordID, Fields: c.fieldInputs(), Indexes: indexes, View: view}
		if c.CompatibilityName != nil {
			input.CompatibilityName = *c.CompatibilityName
		}
		if c.Type != nil {
			input.Type = *c.Type
		}
		if c.System != nil {
			input.System = *c.System
		}
		if c.ValidationMode != nil {
			input.ValidationMode = *c.ValidationMode
		}
		return schema.NewCreateChange(input), true
	case "update":
		if view != nil && (c.Fields != nil || c.Indexes != nil) {
			return schema.Change{}, false
		}
		if view == nil && c.Fields == nil && c.CollectionID == nil {
			return schema.Change{}, false
		}
		return schema.NewUpdateChange(schema.UpdateCollectionInput{
			Name: c.Name, CollectionID: c.CollectionID, CompatibilityName: c.CompatibilityName,
			Type: c.Type, System: c.System, ValidationMode: c.ValidationMode, RecordID: c.RecordID,
			Fields: c.fieldInputs(), Indexes: c.Indexes, View: view,
		}), true
	case "delete":
		return schema.NewDeleteChange(c.Name), true
	default:
		return schema.Change{}, false
	}
}

// Only apply has a client-supplied plan. Both forms derive their intent
// from the same typed change that Preview received.
func (c collectionChangeRequest) applyIntent(actor uuid.UUID, identity applyIdentity) (schema.ApplyIntent, bool) {
	change, ok := c.change()
	if !ok || c.BaseVersion == nil {
		return schema.ApplyIntent{}, false
	}
	plan := schema.Plan{Checksum: c.Checksum, BaseVersion: *c.BaseVersion}
	if !identity.guarded {
		return schema.LegacyApply(change, plan, actor), true
	}
	intent, err := schema.GuardedApply(change, plan, actor, identity.operationID, identity.key)
	return intent, err == nil
}

func (e schemaEndpoints) sampleView(w http.ResponseWriter, r *http.Request) {
	service, ok := e.service.(interface {
		SampleView(context.Context, string) (schema.ViewSample, error)
	})
	if !ok {
		writeSchemaError(w, r, errors.New("schema service is unavailable"))
		return
	}
	var request struct {
		Query string `json:"query"`
	}
	if err := decodeStrictJSON(r, &request); err != nil {
		writeInvalidRequest(w, r)
		return
	}
	result, err := service.SampleView(r.Context(), request.Query)
	if err != nil {
		writeSchemaError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeSchemaError(w http.ResponseWriter, r *http.Request, err error) {
	apiError := APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "Internal server error"}
	var validation *schema.ValidationError
	switch {
	case errors.As(err, &validation):
		status := http.StatusUnprocessableEntity
		code := "validation_failed"
		message := "Schema input is invalid"
		for _, detail := range validation.Details {
			if detail.Code == "collection_referenced" {
				status = http.StatusConflict
				code = "collection_referenced"
				message = "Collection is referenced"
				break
			}
			if detail.Field == "view.sql" {
				code, message = "invalid_view_sql", "SQL view is invalid"
			}
		}
		details := make(map[string][]string, len(validation.Details))
		for _, detail := range validation.Details {
			details[detail.Field] = append(details[detail.Field], detail.Code)
		}
		apiError = APIError{Status: status, Code: code, Message: message, Details: details}
	case errors.Is(err, schema.ErrCollectionNotFound):
		apiError = APIError{Status: http.StatusNotFound, Code: "not_found", Message: "Not found"}
	case errors.Is(err, schema.ErrDataConstraint):
		apiError = APIError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "Existing data violates the schema change"}
	case errors.Is(err, schema.ErrCatalogLimitExceeded):
		apiError = APIError{Status: http.StatusUnprocessableEntity, Code: "catalog_limit_exceeded", Message: "Schema catalog exceeds the supported size"}
	case errors.Is(err, schema.ErrConflict):
		apiError = APIError{Status: http.StatusConflict, Code: "schema_conflict", Message: "Schema plan conflicts with current state"}
	case errors.Is(err, schema.ErrSynchronizationUnavailable), database.Classify(err) == database.KindUnavailable:
		w.Header().Set("Retry-After", "1")
		apiError = APIError{Status: http.StatusServiceUnavailable, Code: "schema_unavailable", Message: "Schema service is unavailable"}
	}
	writeAPIError(w, r, apiError)
}
