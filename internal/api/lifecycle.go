package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type RecordRequestEvent struct {
	Actor          recordops.Principal
	RequestID      string
	Collection     string
	RecordID       string
	IdempotencyKey string
	Limit          int
	Page           int
	PerPage        int
	SkipTotal      bool
	Cursor         string
	Filter         string
	Sort           string
	Expand         string
	Fields         string
	Input          map[string]json.RawMessage
	Result         *recordops.MutationResult
}

type BatchRequestEvent struct {
	Actor      recordops.Principal
	RequestID  string
	Operations []recordops.BatchOperation
	Results    []recordops.MutationResult
}

// SnapshotMutationResult isolates the hook payload from the client response.
func SnapshotMutationResult(result recordops.MutationResult) *recordops.MutationResult {
	cloned := result
	if result.Record == nil {
		return &cloned
	}
	record := *result.Record
	record.Data = cloneMutationData(result.Record.Data)
	cloned.Record = &record
	return &cloned
}

// Normalize to the JSON shape expected by HTTP hooks, without exposing any
// live maps or slices. Decoding straight into float64 silently rounds large
// integers and high-precision decimal fields even when decoding succeeds.
func cloneMutationData(data map[string]any) map[string]any {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var snapshot map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&snapshot) != nil {
		return nil
	}
	normalizeHookNumbers(snapshot)
	return snapshot
}

// Keep ordinary numbers as float64 for existing hooks. Preserve a json.Number
// when converting it would change its JSON representation.
func normalizeHookNumbers(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			v[key] = normalizeHookNumbers(child)
		}
	case []any:
		for i, child := range v {
			v[i] = normalizeHookNumbers(child)
		}
	case json.Number:
		if number, err := v.Float64(); err == nil {
			if raw, err := json.Marshal(number); err == nil && string(raw) == v.String() {
				return number
			}
		}
	}
	return value
}

// SnapshotMutationResults gives each batch result its own mutable record data.
func SnapshotMutationResults(results []recordops.MutationResult) []recordops.MutationResult {
	cloned := make([]recordops.MutationResult, len(results))
	for index, result := range results {
		cloned[index] = *SnapshotMutationResult(result)
	}
	return cloned
}

type SchemaImportRequestEvent struct {
	Mode           string
	ActorID        uuid.UUID
	RequestID      string
	OperationID    uuid.UUID
	IdempotencyKey string
	BaseVersion    int64
	Checksum       string
	Document       schema.SchemaDocument
	Result         *schema.SchemaImportResult
}

type CollectionRequestEvent struct {
	Operation  string             `json:"operation"`
	Name       string             `json:"name,omitempty"`
	ActorID    uuid.UUID          `json:"actorId,omitempty"`
	RequestID  string             `json:"requestId"`
	Collection *schema.Collection `json:"collection,omitempty"`
}

type RecordEnrichEvent struct {
	Collection string         `json:"collection"`
	Record     map[string]any `json:"record"`
}

func cloneSchemaDocument(document schema.SchemaDocument) schema.SchemaDocument {
	raw, err := json.Marshal(document)
	if err != nil {
		return schema.SchemaDocument{}
	}
	var cloned schema.SchemaDocument
	if json.Unmarshal(raw, &cloned) != nil {
		return schema.SchemaDocument{}
	}
	return cloned
}

func cloneSchemaImportResult(result schema.SchemaImportResult) *schema.SchemaImportResult {
	cloned := result
	return &cloned
}

func beginLifecycle(ctx context.Context, hooks *lifecycle.Registry, kind string, data any) (func(error), error) {
	if hooks == nil {
		return func(error) {}, nil
	}
	return hooks.Begin(ctx, &lifecycle.Event{Kind: kind, Data: data})
}

func finishLifecycle(finish func(error), operation func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			finish(errors.New("request operation panicked"))
			panic(recovered)
		}
		finish(err)
	}()
	return operation()
}
