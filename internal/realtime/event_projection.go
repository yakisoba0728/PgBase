package realtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type pendingEvent struct {
	event                             Event
	snapshot, publicRecord, relations []byte
}

func scanPendingEvent(row pgx.CollectableRow) (pendingEvent, error) {
	var item pendingEvent
	e := &item.event
	err := row.Scan(&e.Sequence, &e.EventID, &e.Collection, &e.RecordID, &e.Operation, &e.Version, &item.snapshot, &item.publicRecord, &item.relations)
	return item, err
}

func (r *replaySnapshot) projectEvents(ctx context.Context, collection schema.Collection, request ReadRequest, pending []pendingEvent) ([]Event, error) {
	events := make([]Event, len(pending))
	snapshots := make([][]byte, len(pending))
	for i, item := range pending {
		event, err := r.projectEvent(ctx, collection, item)
		if err != nil {
			return nil, err
		}
		events[i], snapshots[i] = event, item.relations
	}
	if err := filterEventRelations(ctx, r.tx, r.catalog, collection, request, events, snapshots); err != nil {
		return nil, err
	}
	return events, nil
}

// New envelopes carry the public identity as it was at commit time.
// Only legacy records require current identity resolution.
func (r *replaySnapshot) projectEvent(ctx context.Context, collection schema.Collection, item pendingEvent) (Event, error) {
	event := item.event
	event.Action = event.Operation
	hasPublic := len(item.publicRecord) > 0 && string(item.publicRecord) != "null"
	raw := item.snapshot
	if hasPublic {
		raw = item.publicRecord
	}
	record, err := publicSnapshot(collection, raw)
	if err != nil {
		return Event{}, err
	}
	event.Record = record
	if hasPublic {
		event.PublicID, _ = record["id"].(string)
		if event.PublicID == "" {
			return Event{}, errors.New("realtime public record identity missing")
		}
		return event, nil
	}
	if err := r.service.ids.Project(ctx, r.tx, r.catalog, collection, record); err != nil {
		return Event{}, err
	}
	event.PublicID, err = r.service.ids.Public(ctx, r.tx, collection, event.RecordID)
	return event, err
}

func publicSnapshot(collection schema.Collection, raw []byte) (map[string]any, error) {
	physical := map[string]any{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&physical); err != nil {
		return nil, err
	}
	result := map[string]any{"collectionId": collection.ID.String(), "collectionName": collection.Name}
	for _, name := range []string{"id", "created_at", "updated_at"} {
		if value, ok := physical[name]; ok {
			output := name
			if name == "created_at" {
				output = "created"
			}
			if name == "updated_at" {
				output = "updated"
			}
			result[output] = value
		}
	}
	for _, field := range collection.Fields {
		if !field.Hidden && field.Type != schema.TypePassword {
			if value, ok := physical[field.ColumnName]; ok {
				result[field.Name] = value
			}
		}
	}
	return result, nil
}
