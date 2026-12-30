package pgbase

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/recordops"
)

type extensionRecordRequest struct {
	Collection     string                     `json:"collection"`
	ID             string                     `json:"id,omitempty"`
	Cursor         string                     `json:"cursor,omitempty"`
	Limit          int                        `json:"limit,omitempty"`
	Filter         string                     `json:"filter,omitempty"`
	Sort           string                     `json:"sort,omitempty"`
	Expand         string                     `json:"expand,omitempty"`
	Input          map[string]json.RawMessage `json:"input,omitempty"`
	IdempotencyKey string                     `json:"idempotencyKey,omitempty"`
	IfMatch        string                     `json:"ifMatch,omitempty"`
	Operations     []extensionBatchOperation  `json:"operations,omitempty"`
}

type extensionBatchOperation struct {
	Operation      string                     `json:"operation"`
	Collection     string                     `json:"collection"`
	ID             string                     `json:"id,omitempty"`
	Input          map[string]json.RawMessage `json:"input,omitempty"`
	IdempotencyKey string                     `json:"idempotencyKey,omitempty"`
	IfMatch        string                     `json:"ifMatch,omitempty"`
}

type extensionRecordPage struct {
	Items      []map[string]any `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type extensionRecordResult struct {
	Data          map[string]any          `json:"data,omitempty"`
	ETag          string                  `json:"etag,omitempty"`
	Version       int64                   `json:"version,omitempty"`
	EventID       string                  `json:"eventId,omitempty"`
	Replayed      bool                    `json:"replayed,omitempty"`
	Compatibility string                  `json:"compatibility,omitempty"`
	Items         []map[string]any        `json:"items,omitempty"`
	NextCursor    string                  `json:"nextCursor,omitempty"`
	Results       []extensionRecordResult `json:"results,omitempty"`
}

func (host *extensionHost) callRecords(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if host.bridge.records == nil {
		return nil, extensionError("records_unavailable", errors.New("record operations are unavailable"))
	}
	var request extensionRecordRequest
	if err := decodeExtensionInput(raw, &request); err != nil || request.Collection == "" && method != "records.batch" {
		return nil, extensionError("invalid_record_request", err)
	}
	if method == "records.batch" {
		return host.callRecordBatch(ctx, request.Operations)
	}
	event := &api.RecordRequestEvent{
		Actor: host.principal, RequestID: host.requestID, Collection: request.Collection,
	}
	if method == "records.get" || method == "records.update" || method == "records.delete" {
		if request.ID == "" {
			return nil, extensionError("invalid_record_request", errors.New("record id is required"))
		}
		event.RecordID = request.ID
	}

	switch method {
	case "records.list":
		event.Limit, event.Cursor = request.Limit, request.Cursor
		event.Filter, event.Sort, event.Expand = request.Filter, request.Sort, request.Expand
		if event.Limit == 0 {
			event.Limit = 50
		}
		return host.runRecordRequest(ctx, HookRecordListRequest, event, func() (any, error) {
			page, err := host.bridge.records.List(ctx, recordops.ListRequest{
				Principal: host.principal, RequestID: host.requestID, Collection: request.Collection,
				Cursor: event.Cursor, Limit: event.Limit, Filter: event.Filter, Sort: event.Sort, Expand: event.Expand,
			})
			if page.Items == nil {
				page.Items = []map[string]any{}
			}
			return extensionRecordPage{Items: page.Items, NextCursor: page.NextCursor}, err
		})
	case "records.get":
		event.Expand = request.Expand
		return host.runRecordRequest(ctx, HookRecordViewRequest, event, func() (any, error) {
			record, err := host.bridge.records.Get(ctx, recordops.GetRequest{
				Principal: host.principal, RequestID: host.requestID, Collection: request.Collection,
				PublicID: event.RecordID, Expand: event.Expand,
			})
			return publicRecordResult(record, recordops.MutationResult{}), err
		})
	case "records.create":
		event.IdempotencyKey, event.Input = request.IdempotencyKey, cloneRawFields(request.Input)
		return host.mutateRecord(ctx, HookRecordCreateRequest, event, func() (recordops.MutationResult, error) {
			return host.bridge.records.Create(ctx, recordops.CreateRequest{
				Principal: host.principal, RequestID: host.requestID, Collection: request.Collection,
				Input: event.Input, IdempotencyKey: request.IdempotencyKey,
			})
		})
	case "records.update":
		event.Input = cloneRawFields(request.Input)
		return host.mutateRecord(ctx, HookRecordUpdateRequest, event, func() (recordops.MutationResult, error) {
			return host.bridge.records.Update(ctx, recordops.UpdateRequest{
				Principal: host.principal, RequestID: host.requestID, Collection: request.Collection,
				PublicID: event.RecordID, Input: event.Input, IfMatch: extensionIfMatch(request.IfMatch),
			})
		})
	case "records.delete":
		return host.mutateRecord(ctx, HookRecordDeleteRequest, event, func() (recordops.MutationResult, error) {
			return host.bridge.records.Delete(ctx, recordops.DeleteRequest{
				Principal: host.principal, RequestID: host.requestID, Collection: request.Collection,
				PublicID: event.RecordID, IfMatch: extensionIfMatch(request.IfMatch),
			})
		})
	default:
		return nil, extensionError("unsupported_operation", nil)
	}
}

// The hook observes the original operation error before the extension-facing
// error conversion. A veto skips the operation and is returned unchanged.
func (host *extensionHost) runRecordRequest(ctx context.Context, kind string, data any, run func() (any, error)) (json.RawMessage, error) {
	hooks := host.bridge.hooks
	if hooks == nil {
		return marshalExtensionResult(run())
	}
	var result any
	var operationErr error
	err := hooks.Run(ctx, &HookEvent{Kind: kind, Data: data}, func() error {
		result, operationErr = run()
		return operationErr
	})
	if err != nil && operationErr == nil {
		return nil, err
	}
	return marshalExtensionResult(result, operationErr)
}

func (host *extensionHost) mutateRecord(ctx context.Context, kind string, event *api.RecordRequestEvent, run func() (recordops.MutationResult, error)) (json.RawMessage, error) {
	return host.runRecordRequest(ctx, kind, event, func() (any, error) {
		result, err := run()
		if host.bridge.hooks != nil {
			event.Result = api.SnapshotMutationResult(result)
		}
		return publicMutationResult(result), err
	})
}

func (host *extensionHost) callRecordBatch(ctx context.Context, operations []extensionBatchOperation) (json.RawMessage, error) {
	if len(operations) == 0 || len(operations) > 50 {
		return nil, extensionError("invalid_record_request", errors.New("batch operation count is invalid"))
	}
	converted := make([]recordops.BatchOperation, len(operations))
	for index, operation := range operations {
		switch operation.Operation {
		case "create":
			input := cloneRawFields(operation.Input)
			if operation.ID != "" {
				if input == nil {
					input = make(map[string]json.RawMessage)
				}
				encoded, _ := json.Marshal(operation.ID)
				input["id"] = encoded
			}
			converted[index].Create = &recordops.CreateRequest{Collection: operation.Collection, Input: input, IdempotencyKey: operation.IdempotencyKey}
		case "update":
			converted[index].Update = &recordops.UpdateRequest{Collection: operation.Collection, PublicID: operation.ID, Input: operation.Input, IfMatch: extensionIfMatch(operation.IfMatch)}
		case "upsert":
			converted[index].Upsert = &recordops.UpdateRequest{Collection: operation.Collection, PublicID: operation.ID, Input: operation.Input, IfMatch: extensionIfMatch(operation.IfMatch)}
		case "delete":
			converted[index].Delete = &recordops.DeleteRequest{Collection: operation.Collection, PublicID: operation.ID, IfMatch: extensionIfMatch(operation.IfMatch)}
		default:
			return nil, extensionError("invalid_record_request", errors.New("batch operation is invalid"))
		}
	}
	event := &api.BatchRequestEvent{Actor: host.principal, RequestID: host.requestID, Operations: converted}
	return host.runRecordRequest(ctx, HookRecordBatchRequest, event, func() (any, error) {
		results, err := host.bridge.records.Batch(ctx, recordops.BatchRequest{
			Principal: host.principal, RequestID: host.requestID, Operations: event.Operations,
		})
		if host.bridge.hooks != nil {
			event.Results = api.SnapshotMutationResults(results)
		}
		if err != nil {
			return nil, err
		}
		public := make([]extensionRecordResult, len(results))
		for index, result := range results {
			public[index] = publicMutationResult(result)
		}
		return extensionRecordResult{Results: public}, nil
	})
}

func publicRecordResult(record recordops.Record, mutation recordops.MutationResult) extensionRecordResult {
	return extensionRecordResult{Data: record.Data, ETag: record.ETag, Version: record.Version,
		EventID: emptyUUID(mutation.EventID), Replayed: mutation.Replayed, Compatibility: string(mutation.Compatibility)}
}

func publicMutationResult(result recordops.MutationResult) extensionRecordResult {
	if result.Record == nil {
		return extensionRecordResult{EventID: emptyUUID(result.EventID), Replayed: result.Replayed, Compatibility: string(result.Compatibility)}
	}
	return publicRecordResult(*result.Record, result)
}

func emptyUUID(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func extensionIfMatch(value string) recordops.EntityTagSet {
	if value == "" {
		return recordops.EntityTagSet{}
	}
	if value == "*" {
		return recordops.EntityTagSet{Present: true, Any: true}
	}
	return recordops.EntityTagSet{Present: true, Values: []string{value}}
}
