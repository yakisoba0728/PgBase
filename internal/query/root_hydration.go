package query

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const rootHydrationBatchSize = 16

type rootStub struct {
	id           uuid.UUID
	cursorValues []json.RawMessage
}

type rootHydrator struct {
	querier     relation.RowsQuerier
	bindings    *relation.Bindings
	collection  schema.Collection
	bindErr     error
	catalog     schema.Catalog
	principal   Principal
	ruleContext *accessrule.RequestContext
	project     func(map[string]any) map[string]any
}

func newRootHydrator(querier relation.RowsQuerier, catalog schema.Catalog, collection schema.Collection, principals ...Principal) *rootHydrator {
	bindings, err := relation.Bind(catalog, collection)
	principal := Principal{Kind: identity.Administrator, ID: uuid.MustParse("00000000-0000-0000-0000-000000000001")}
	if len(principals) == 1 {
		principal = principals[0]
	}
	return &rootHydrator{querier: querier, bindings: bindings, collection: collection, bindErr: err, catalog: catalog, principal: principal}
}

func compactRootCandidate(candidate pageCandidate) (rootStub, error) {
	if candidate.id == uuid.Nil || candidate.root == nil {
		return rootStub{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	id, err := canonicalRecordID(candidate.root)
	if err != nil || id != candidate.id {
		return rootStub{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	return rootStub{id: id, cursorValues: cloneCursorValues(candidate.cursorValues)}, nil
}

func (h *rootHydrator) replaySequential(ctx context.Context, stubs []rootStub, visit func(pageCandidate) (bool, error)) (int, error) {
	if h == nil || len(stubs) == 0 {
		return 0, nil
	}
	if h.bindErr != nil {
		return 0, relationHydrationFailure(h.bindErr)
	}
	if len(stubs) > maximumPageLimit || h.bindings == nil || visit == nil {
		return 0, relationHydrationFailure(relation.ErrInvalidBinding)
	}
	ids := make([]uuid.UUID, len(stubs))
	for index, stub := range stubs {
		ids[index] = stub.id
	}
	// ReplayHydratedSequential verifies IDs and ordinals against the stubs.
	// Project only after any target visibility filtering, keeping cursor keys
	// independent of the fields requested for the response.
	emit := func(index int, record map[string]any) (bool, error) {
		if h.project != nil {
			record = h.project(record)
		}
		stub := stubs[index]
		return visit(pageCandidate{
			id: stub.id, root: record, wire: record, hydrated: true,
			cursorValues: cloneCursorValues(stub.cursorValues),
		})
	}

	// Administrators can stop at the first lookahead. Other callers need the
	// entire batch for the visibility query, after the replay rows are closed.
	stream := h.principal.Kind == identity.Administrator
	var records []map[string]any
	if !stream {
		records = make([]map[string]any, 0, len(stubs))
	}
	index := 0
	var callbackErr error
	visited, err := h.bindings.ReplayHydratedSequential(ctx, h.querier, ids, h.decodeRow,
		func(_ uuid.UUID, record map[string]any) bool {
			if !stream {
				records = append(records, record)
				return true
			}
			keep, err := emit(index, record)
			index++
			callbackErr = err
			return err == nil && keep
		})
	if callbackErr != nil {
		return visited, callbackErr
	}
	if err != nil || stream {
		return visited, relationHydrationFailure(err)
	}
	tx, ok := h.querier.(pgx.Tx)
	if !ok {
		return 0, relationHydrationFailure(relation.ErrInvalidBinding)
	}
	if err := filterRelationValues(ctx, tx, h.catalog, h.collection, records, h.principal, h.ruleContext); err != nil {
		return 0, err
	}
	for i, record := range records {
		keep, err := emit(i, record)
		if err != nil {
			return i, err
		}
		if !keep {
			return i + 1, nil
		}
	}
	return len(records), nil
}

func (h *rootHydrator) decodeRow(row pgx.Row) (uuid.UUID, map[string]any, error) {
	record, err := EncodeRecord(h.collection, row)
	if err != nil {
		return uuid.Nil, nil, err
	}
	id, err := canonicalRecordID(record)
	return id, record, err
}

func (h *rootHydrator) release(candidate *pageCandidate) {
	if h == nil || candidate == nil || !candidate.hydrated {
		return
	}
	candidate.root = nil
	candidate.wire = nil
	candidate.hydrated = false
}

func (h *rootHydrator) ensurePrefix(ctx context.Context, candidates []pageCandidate, keep int) (int, error) {
	if keep < 0 || keep > len(candidates) {
		return 0, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	promoted := 0
	for start := 0; start < keep; {
		indices := make([]int, 0, rootHydrationBatchSize)
		stubs := make([]rootStub, 0, rootHydrationBatchSize)
		for index := start; index < keep && len(stubs) < rootHydrationBatchSize; index++ {
			start = index + 1
			if candidates[index].hydrated {
				continue
			}
			indices = append(indices, index)
			stubs = append(stubs, rootStub{id: candidates[index].id, cursorValues: cloneCursorValues(candidates[index].cursorValues)})
		}
		if len(stubs) == 0 {
			continue
		}
		attached := 0
		visited, err := h.replaySequential(ctx, stubs, func(candidate pageCandidate) (bool, error) {
			target := &candidates[indices[attached]]
			candidate.wireBytes = target.wireBytes
			candidate.wireMeasured = target.wireMeasured
			candidate.oversized = target.oversized
			*target = candidate
			attached++
			return true, nil
		})
		promoted += visited
		if err != nil {
			return promoted, err
		}
		if visited != len(stubs) {
			return promoted, relationHydrationFailure(relation.ErrInvalidStoredValue)
		}
	}
	return promoted, nil
}
