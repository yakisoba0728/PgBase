package filestore

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/observability"
)

type storageRecorder struct{ events []observability.Event }

func (r *storageRecorder) Record(_ context.Context, event observability.Event) {
	r.events = append(r.events, event)
}

func TestStorageCallsReportBoundedOutcomes(t *testing.T) {
	recorder := &storageRecorder{}
	controller := &StorageController{}
	controller.observe(context.Background(), observability.OperationStoragePut, time.Now(), nil)
	controller.SetRecorder(recorder)
	started := time.Now()
	controller.observe(context.Background(), observability.OperationStoragePut, started, nil)
	controller.observe(context.Background(), observability.OperationStorageGet, started, ErrNotFound)
	controller.observe(context.Background(), observability.OperationStorageGet, started, fs.ErrNotExist)
	controller.observe(context.Background(), observability.OperationStorageDelete, started, context.Canceled)
	controller.observe(context.Background(), observability.OperationStorageDelete, started, errors.New("s3: access denied"))
	want := []struct {
		operation observability.Operation
		outcome   observability.Outcome
	}{
		{observability.OperationStoragePut, observability.OutcomeSuccess},
		{observability.OperationStorageGet, observability.OutcomeSuccess},
		{observability.OperationStorageGet, observability.OutcomeSuccess},
		{observability.OperationStorageDelete, observability.OutcomeCanceled},
		{observability.OperationStorageDelete, observability.OutcomeFailure},
	}
	if len(recorder.events) != len(want) {
		t.Fatalf("events = %+v", recorder.events)
	}
	for index, event := range recorder.events {
		if event.Operation() != want[index].operation || event.Outcome() != want[index].outcome ||
			event.Component() != observability.ComponentStorage {
			t.Fatalf("event %d = %s/%s/%s", index, event.Component(), event.Operation(), event.Outcome())
		}
	}
}

func TestSizedAndStreamingWritesChargeOneOperationPerCall(t *testing.T) {
	recorder := &storageRecorder{}
	controller := &StorageController{recorder: recorder}
	store := &sizedRecordingStore{migrationMemoryStore: migrationMemoryStore{values: map[string][]byte{}}, sizes: map[string]int64{}}
	ctx := context.WithValue(t.Context(), storageLeaseContextKey{}, storageLease{controller: controller, store: store})
	if err := controller.PutSized(ctx, "known", strings.NewReader("abc"), 3); err != nil {
		t.Fatal(err)
	}
	if err := controller.Put(ctx, "stream", strings.NewReader("xyz")); err != nil {
		t.Fatal(err)
	}
	if len(store.sizes) != 1 || store.sizes["known"] != 3 || string(store.values["stream"]) != "xyz" {
		t.Fatalf("sizes=%v data=%v", store.sizes, store.values)
	}
	if len(recorder.events) != 2 {
		t.Fatalf("events=%v", recorder.events)
	}
	for _, event := range recorder.events {
		if event.Operation() != observability.OperationStoragePut || event.Outcome() != observability.OutcomeSuccess {
			t.Fatalf("event=%v", event)
		}
	}
}
