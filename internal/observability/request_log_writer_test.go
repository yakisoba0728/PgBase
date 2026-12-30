package observability

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestRequestBatchFlushDrainsOnlyAdmittedEntriesAndJoinsFailures(t *testing.T) {
	queue := make(chan RequestEntry, 4)
	for id := uint64(2); id <= 5; id++ {
		queue <- RequestEntry{ID: id}
	}
	first, last := errors.New("first batch"), errors.New("partial batch")
	var batches [][]uint64
	w := requestBatchWriter{
		pending: make([]RequestEntry, 0, 2),
		persist: func(ctx context.Context, entries []RequestEntry) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("persistence lacks a deadline")
			}
			var ids []uint64
			for _, entry := range entries {
				ids = append(ids, entry.ID)
			}
			batches = append(batches, ids)
			switch len(batches) {
			case 1:
				queue <- RequestEntry{ID: 6}
				return first
			case 3:
				return last
			default:
				return nil
			}
		},
	}
	if err := w.add(RequestEntry{ID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.flush(queue); !errors.Is(err, first) || !errors.Is(err, last) {
		t.Fatalf("flush error = %v", err)
	}
	if len(queue) != 1 || len(w.pending) != 0 || !reflect.DeepEqual(batches, [][]uint64{{1, 2}, {3, 4}, {5}}) {
		t.Fatalf("batches = %v, queued = %d, pending = %d", batches, len(queue), len(w.pending))
	}
	if err := w.flush(queue); err != nil || !reflect.DeepEqual(batches[3:], [][]uint64{{6}}) {
		t.Fatalf("next flush = %v, err = %v", batches, err)
	}
}

func TestNewRequestLogWithoutPoolUsesOnlyRecentHistory(t *testing.T) {
	log := NewRequestLog(nil, RequestLogOptions{BatchSize: 1})
	if log.queue != nil || log.done != nil {
		t.Fatal("unexpected persistence worker")
	}
	log.Record("GET", "/orders", 200, time.Millisecond)
	log.Record("GET", "/other", 200, time.Millisecond)
	log.Record("GET", "/orders", 200, time.Millisecond)
	filter := RequestFilter{Route: "/orders", Limit: 1}
	page, err := log.Search(t.Context(), filter)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != 3 || page.NextBefore != 3 {
		t.Fatalf("first page = %+v, err = %v", page, err)
	}
	filter.Before = page.NextBefore
	page, err = log.Search(t.Context(), filter)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != 1 || page.NextBefore != 0 {
		t.Fatalf("last page = %+v, err = %v", page, err)
	}
	if err := log.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := log.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}
