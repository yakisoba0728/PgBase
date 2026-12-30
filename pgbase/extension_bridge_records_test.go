package pgbase

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/recordops"
)

func TestExtensionMutationHookCannotChangeTheReturnedRecord(t *testing.T) {
	hooks := &HookRegistry{}
	host := &extensionHost{bridge: &extensionBridge{hooks: hooks}}
	called := false
	_, err := hooks.On(HookRecordCreateRequest, Hook{After: func(_ context.Context, event *HookEvent) {
		data := event.Data.(*RecordRequestEvent).Result.Record.Data
		data["details"].(map[string]any)["title"] = "edited"
		called = true
	}})
	if err != nil {
		t.Fatal(err)
	}
	details := map[string]any{"title": "original"}
	body, err := host.mutateRecord(t.Context(), HookRecordCreateRequest, &RecordRequestEvent{}, func() (recordops.MutationResult, error) {
		return recordops.MutationResult{Record: &recordops.Record{Data: map[string]any{"details": details}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var response extensionRecordResult
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if !called || details["title"] != "original" || response.Data["details"].(map[string]any)["title"] != "original" {
		t.Fatalf("after hook changed the result: %s", body)
	}
}

func TestExtensionRequestVetoSkipsTheOperationAndFinishesOnce(t *testing.T) {
	hooks := &HookRegistry{}
	host := &extensionHost{bridge: &extensionBridge{hooks: hooks}}
	veto := errors.New("veto")
	var results []error
	_, err := hooks.On(HookRecordBatchRequest, Hook{
		Before: func(context.Context, *HookEvent) error { return veto },
		After:  func(_ context.Context, event *HookEvent) { results = append(results, event.Err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.runRecordRequest(t.Context(), HookRecordBatchRequest, &BatchRequestEvent{}, func() (any, error) {
		t.Fatal("batch ran after a veto")
		return nil, nil
	})
	if !errors.Is(err, veto) || len(results) != 1 || !errors.Is(results[0], veto) {
		t.Fatalf("operation=%v, after=%v", err, results)
	}
}
