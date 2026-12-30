package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/responseprojection"
)

type hookBatchService struct {
	fakeRecordService
	calls int
}

func (s *hookBatchService) Batch(_ context.Context, request recordops.BatchRequest) ([]recordops.MutationResult, error) {
	s.calls++
	results := make([]recordops.MutationResult, len(request.Operations))
	return results, request.PrepareResponse(results)
}

func TestBatchResponseBudgetIncludesWireFraming(t *testing.T) {
	result := recordops.MutationResult{Record: &recordops.Record{
		Data: map[string]any{"id": "public-id", "target": "<&>", "omitted": "other"},
		ETag: `"tag"`, Version: 7,
	}}
	projection, err := responseprojection.CompileProjection("id,target")
	if err != nil {
		t.Fatal(err)
	}
	results := []recordops.MutationResult{result, {}}
	for _, statuses := range [][]int{nil, {http.StatusOK, http.StatusNoContent}} {
		encoded, err := encodeBatchResponse(results, statuses, projection, maximumBatchResponseBytes)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Results []batchResult `json:"results"`
		}
		if err := json.Unmarshal(encoded, &response); err != nil || len(response.Results) != 2 {
			t.Fatalf("response=%s, error=%v", encoded, err)
		}
		data := response.Results[0].Record
		if len(statuses) != 0 {
			data, _ = response.Results[0].Body.(map[string]any)
			if response.Results[0].Headers["ETag"] != result.Record.ETag || response.Results[1].Status != http.StatusNoContent {
				t.Fatalf("missing compatibility framing: %s", encoded)
			}
		}
		if len(data) != 2 || data["id"] != "public-id" || data["target"] != "<&>" {
			t.Fatalf("invalid public projection: %s", encoded)
		}
		if _, err := encodeBatchResponse(results, statuses, projection, len(encoded)); err != nil {
			t.Fatalf("response at the byte limit: %v", err)
		}
		if _, err := encodeBatchResponse(results, statuses, projection, len(encoded)-1); !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("response one byte over the limit: %v", err)
		}
	}
}

func TestBatchHooksKeepHTTPResultStatusesAlignedWithOperations(t *testing.T) {
	registry := &lifecycle.Registry{}
	_, err := registry.On("record.batch", lifecycle.Hook{Before: func(_ context.Context, event *lifecycle.Event) error {
		batch := event.Data.(*BatchRequestEvent)
		batch.Operations[0] = recordops.BatchOperation{Create: &recordops.CreateRequest{Collection: "posts", Input: map[string]json.RawMessage{}}}
		batch.Operations = append(batch.Operations, recordops.BatchOperation{Update: &recordops.UpdateRequest{Collection: "posts", PublicID: "second", Input: map[string]json.RawMessage{}}})
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	service := &hookBatchService{}
	dependencies := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, service)
	dependencies.LifecycleHooks = registry
	request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", `{"requests":[{"method":"DELETE","url":"/api/v1/collections/posts/records/first"}]}`, true)
	response := httptest.NewRecorder()
	mustRouter(t, dependencies).ServeHTTP(response, request)
	var result struct {
		Results []batchResult `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || service.calls != 1 || len(result.Results) != 2 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, service.calls, response.Body.String())
	}
	if result.Results[0].Status != http.StatusCreated || result.Results[1].Status != http.StatusOK {
		t.Fatalf("results=%+v", result.Results)
	}
}

func TestBatchHooksCannotExceedRequestLimit(t *testing.T) {
	registry := &lifecycle.Registry{}
	afterCalls := 0
	_, err := registry.On("record.batch", lifecycle.Hook{
		Before: func(_ context.Context, event *lifecycle.Event) error {
			batch := event.Data.(*BatchRequestEvent)
			operation := batch.Operations[0]
			batch.Operations = make([]recordops.BatchOperation, 51)
			for index := range batch.Operations {
				batch.Operations[index] = operation
			}
			return nil
		},
		After: func(_ context.Context, event *lifecycle.Event) {
			afterCalls++
			if event.Err == nil {
				t.Error("oversized batch reported success to hook")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &hookBatchService{}
	dependencies := recordTestDependencies(&fakeAdminAuth{authenticateAdmin: validSession().Administrator}, service)
	dependencies.LifecycleHooks = registry
	request := authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch", `{"operations":[{"operation":"delete","collection":"posts","id":"first"}]}`, true)
	response := httptest.NewRecorder()
	mustRouter(t, dependencies).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || service.calls != 0 || afterCalls != 1 {
		t.Fatalf("status=%d calls=%d after=%d body=%s", response.Code, service.calls, afterCalls, response.Body.String())
	}
}

func TestMultipartHookBindingsFreezeMutableSlices(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*recordops.UpdateRequest)
	}{
		{"precondition", func(op *recordops.UpdateRequest) { op.IfMatch.Values[0] = `"new"` }},
		{"attachment field", func(op *recordops.UpdateRequest) { op.SidecarFields[0] = "other" }},
		{"attachment fingerprint", func(op *recordops.UpdateRequest) { op.SidecarContext[0]++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := &recordops.UpdateRequest{
				Collection: "posts", PublicID: "p1", Input: map[string]json.RawMessage{},
				IfMatch:       recordops.EntityTagSet{Present: true, Values: []string{`"old"`}},
				SidecarFields: []string{"cover"}, SidecarContext: []byte{1},
			}
			operations := []recordops.BatchOperation{{Update: op}}
			bindings := newBatchAttachmentBindings(operations)
			op.Input["title"] = json.RawMessage(`"updated"`)
			if !bindings.compatible(operations) {
				t.Fatal("input edit changed the attachment binding")
			}
			tc.change(op)
			if bindings.compatible(operations) {
				t.Fatal("in-place change was not detected")
			}
		})
	}
}
