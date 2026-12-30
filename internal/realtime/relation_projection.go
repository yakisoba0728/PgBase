package realtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type eventRelationProjection struct {
	record map[string]any
	field  schema.Field
	ids    []uuid.UUID
	values []string
}

// Replay keeps the event's original values, but checks each original target
// against today's policy. Public IDs cannot be used for that lookup: a deleted
// target's public ID may already belong to another record. Legacy envelopes
// without stable relation metadata therefore redact their relation values.
func filterEventRelations(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, request ReadRequest, events []Event, rawSnapshots [][]byte) error {
	if request.Principal.Kind == identity.Administrator {
		return nil
	}
	groups, err := collectEventRelations(collection, events, rawSnapshots)
	if err != nil || len(groups) == 0 {
		return err
	}
	// Look up the target collections in one pass. Keep the lock acquisition
	// order stable even though the input and catalog maps are unordered.
	for _, candidate := range catalog.Collections {
		if group := groups[candidate.ID]; group != nil {
			group.target = candidate
		}
	}
	targets := slices.SortedFunc(maps.Keys(groups), func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})
	for _, id := range targets {
		group := groups[id]
		if group.target.ID == uuid.Nil {
			return schema.ErrConflict
		}
		visible, err := query.VisibleRelationIDs(ctx, tx, catalog, group.target, request.Principal, slices.Collect(maps.Keys(group.ids)), request.RuleContext)
		if errors.Is(err, recordaccess.ErrDenied) {
			continue
		}
		if err != nil {
			return err
		}
		group.visible = visible
	}
	for _, group := range groups {
		for _, projection := range group.projections {
			projection.apply(group.visible)
		}
	}
	return nil
}

// All fields pointing to the same collection share one policy lookup. Keep
// the original IDs on each projection to preserve order and repeated values.
type relationGroup struct {
	target      schema.Collection
	ids         map[uuid.UUID]bool
	visible     map[uuid.UUID]bool
	projections []eventRelationProjection
}

func collectEventRelations(collection schema.Collection, events []Event, rawSnapshots [][]byte) (map[uuid.UUID]*relationGroup, error) {
	groups := make(map[uuid.UUID]*relationGroup)
	for index, event := range events {
		var snapshots map[uuid.UUID]recordartifact.RelationSnapshot
		if len(rawSnapshots[index]) != 0 {
			if err := json.Unmarshal(rawSnapshots[index], &snapshots); err != nil {
				return nil, errors.New("invalid realtime relation snapshot")
			}
		}
		for _, field := range collection.Fields {
			if field.Type != schema.TypeRelation || field.Relation == nil {
				continue
			}
			value, present := event.Record[field.Name]
			if !present {
				continue
			}
			snapshot, present := snapshots[field.ID]
			if !present || snapshot.TargetCollectionID != field.Relation.TargetCollectionID || snapshot.Cardinality != field.Relation.Cardinality {
				clearEventRelation(event.Record, field)
				continue
			}
			values, err := eventRelationValues(field, value, snapshot.IDs)
			if err != nil {
				return nil, err
			}
			group := groups[snapshot.TargetCollectionID]
			if group == nil {
				group = &relationGroup{ids: make(map[uuid.UUID]bool)}
				groups[snapshot.TargetCollectionID] = group
			}
			group.projections = append(group.projections, eventRelationProjection{record: event.Record, field: field, ids: snapshot.IDs, values: values})
			for _, id := range snapshot.IDs {
				group.ids[id] = true
			}
		}
	}
	return groups, nil
}

func (p eventRelationProjection) apply(visible map[uuid.UUID]bool) {
	if p.field.Relation.Cardinality == schema.RelationSingle {
		if len(p.ids) == 0 || !visible[p.ids[0]] {
			p.record[p.field.Name] = nil
		}
		return
	}
	values := make([]string, 0, len(p.values))
	for index, id := range p.ids {
		if visible[id] {
			values = append(values, p.values[index])
		}
	}
	p.record[p.field.Name] = values
}

func clearEventRelation(record map[string]any, field schema.Field) {
	if field.Relation.Cardinality == schema.RelationSingle {
		record[field.Name] = nil
	} else {
		record[field.Name] = []string{}
	}
}

func eventRelationValues(field schema.Field, value any, ids []uuid.UUID) ([]string, error) {
	invalid := errors.New("invalid realtime relation snapshot")
	var values []string
	if field.Relation.Cardinality == schema.RelationSingle {
		if value != nil {
			text, ok := value.(string)
			if !ok || text == "" {
				return nil, invalid
			}
			values = []string{text}
		}
	} else {
		switch raw := value.(type) {
		case []string:
			values = raw
		case []any:
			for _, item := range raw {
				text, ok := item.(string)
				if !ok || text == "" {
					return nil, invalid
				}
				values = append(values, text)
			}
		default:
			return nil, invalid
		}
	}
	if len(values) != len(ids) {
		return nil, invalid
	}
	for _, id := range ids {
		if id == uuid.Nil {
			return nil, invalid
		}
	}
	return values, nil
}
