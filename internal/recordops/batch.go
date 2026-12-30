package recordops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/query"
)

// HTTP admission applies the published operator limit (50 by default).
// The transaction kernel must accommodate the full supported setting range.
const maximumBatchOperations = 100

// Bound the internal results as operations accumulate. HTTP callers also
// check the final public response, which can grow when IDs are projected.
const maximumBatchResponseBytes = 48<<20 + 4<<10

type batchMutationKey struct{}

// Batch executes ordered mutations in one PostgreSQL transaction. Existing
// mutation kernels detect the transaction context and never open a nested tx.
func (s *Service) Batch(ctx context.Context, request BatchRequest) (results []MutationResult, err error) {
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return nil, err
	}
	if len(request.Operations) == 0 || len(request.Operations) > maximumBatchOperations {
		return nil, &Error{Code: CodeInvalidRequest}
	}
	if _, nested := ctx.Value(mutationHookKey{}).(*mutationHookRun); nested {
		return nil, ErrNestedCompoundMutation
	}
	// Register the membership writer before the batch transaction pins schema
	// state. Upsert identity resolution also pins that state, and registering a
	// lazy writer afterward would wait on the transaction that owns the pin.
	writer, err := s.members.writer(ctx)
	if err != nil {
		return nil, unavailableMembership(err)
	}
	ctx = context.WithValue(ctx, compoundMembershipKey{}, compoundMembership{provider: s.members, writer: writer})
	ctx, hooks := s.hookContext(ctx)
	if hooks != nil {
		hooks.deferAfter++
		defer hooks.finishOperation(ctx, &err, true)
	}
	err = s.compoundTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ctx = context.WithValue(ctx, batchMutationKey{}, true)
		results = make([]MutationResult, 0, len(request.Operations))
		publicRecords := make([]map[string]any, 0, len(request.Operations))
		responseBytes := 0
		for index, operation := range request.Operations {
			if !operation.valid() {
				return &Error{Code: CodeInvalidRequest}
			}
			result, err := s.batchOperation(ctx, tx, request, operation)
			if err != nil {
				return fmt.Errorf("batch operation %d: %w", index, err)
			}
			var publicData map[string]any
			if result.Record != nil {
				catalog, err := s.schemas.EnsureCurrent(ctx, tx)
				if err != nil {
					return err
				}
				collection := catalog.Collections[operation.CollectionName()]
				publicData, err = s.publicMutationData(ctx, tx, catalog, collection, result)
				if err != nil {
					return err
				}
			}
			publicRecords = append(publicRecords, publicData)
			results = append(results, result)
			encoded, err := json.Marshal(result.Record)
			if err != nil {
				return err
			}
			responseBytes += len(encoded)
			if responseBytes > maximumBatchResponseBytes {
				return &Error{Code: CodeInvalidRequest}
			}
		}
		return s.finishBatch(ctx, tx, request, results, publicRecords)
	})
	if err != nil {
		return nil, membershipBoundaryError(err)
	}
	return results, nil
}

// Sidecars and validators read internal IDs. Keep the public IDs captured at
// each operation, even if a later operation has deleted their records.
func (s *Service) finishBatch(ctx context.Context, tx pgx.Tx, request BatchRequest, results []MutationResult, publicRecords []map[string]any) error {
	for _, participant := range request.Participants {
		if participant == nil {
			return &Error{Code: CodeInvalidRequest}
		}
		if err := participant.CommitBatch(ctx, tx, results); err != nil {
			return err
		}
	}
	if err := s.validateTransaction(ctx, tx, request, results); err != nil {
		return err
	}
	catalog, err := s.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return err
	}
	for index, operation := range request.Operations {
		name := operation.CollectionName()
		if collection, ok := catalog.Collections[name]; ok {
			if results[index].Record != nil {
				results[index].Record.Data = publicRecords[index]
			}
			projectMutationResult(collection, request.Principal, &results[index])
		}
	}
	if request.PrepareResponse != nil {
		return request.PrepareResponse(results)
	}
	return nil
}

func (operation BatchOperation) valid() bool {
	selected := 0
	for _, present := range [...]bool{operation.Create != nil, operation.Update != nil, operation.Delete != nil, operation.Upsert != nil} {
		if present {
			selected++
		}
	}
	return selected == 1
}

// CollectionName identifies the collection for the record write and its
// transaction participants. An empty operation has no collection.
func (operation BatchOperation) CollectionName() string {
	switch {
	case operation.Create != nil:
		return operation.Create.Collection
	case operation.Update != nil:
		return operation.Update.Collection
	case operation.Upsert != nil:
		return operation.Upsert.Collection
	case operation.Delete != nil:
		return operation.Delete.Collection
	}
	return ""
}

func (s *Service) batchOperation(ctx context.Context, tx pgx.Tx, batch BatchRequest, operation BatchOperation) (MutationResult, error) {
	if operation.Create != nil {
		request := *operation.Create
		request.Principal, request.RequestID = batch.Principal, batch.RequestID
		request.RuleContext = batch.RuleContext
		return s.Create(ctx, request)
	}
	if operation.Delete != nil {
		request := *operation.Delete
		request.Principal, request.RequestID = batch.Principal, batch.RequestID
		request.RuleContext = batch.RuleContext
		return s.Delete(ctx, request)
	}
	update := operation.Update
	if operation.Upsert != nil {
		update = operation.Upsert
	}
	request := *update
	request.Principal, request.RequestID = batch.Principal, batch.RequestID
	request.RuleContext = batch.RuleContext
	if operation.Upsert != nil {
		return s.batchUpsert(ctx, tx, request)
	}
	return s.Update(ctx, request)
}

func (s *Service) batchUpsert(ctx context.Context, tx pgx.Tx, request UpdateRequest) (MutationResult, error) {
	catalog, err := s.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return MutationResult{}, err
	}
	collection, ok := catalog.Collections[request.Collection]
	if !ok || collection.TableName == "" {
		return s.Update(ctx, request)
	}
	tableName := collection.TableName
	var exists bool
	resolvedID, resolveErr := s.resolveRecordIDInCatalog(ctx, tx, catalog, request.Collection, request.ID, request.PublicID)
	if resolveErr != nil && !errors.Is(resolveErr, query.ErrRecordNotFound) {
		return MutationResult{}, resolveErr
	}
	if resolveErr == nil {
		request.ID = resolvedID
		if err := tx.QueryRow(ctx, `select exists(select 1 from `+pgx.Identifier{"app", tableName}.Sanitize()+` where id=$1)`, resolvedID).Scan(&exists); err != nil {
			return MutationResult{}, err
		}
	}
	// Preserve conditional PUT semantics for an absent row. Creating here
	// would discard If-Match and could resurrect a concurrently deleted row.
	if exists || request.IfMatch.Present {
		return s.Update(ctx, request)
	}
	input := cloneRawInput(request.Input)
	publicID := request.PublicID
	if publicID == "" && request.ID != uuid.Nil {
		publicID = request.ID.String()
	}
	encodedID, err := json.Marshal(publicID)
	if err != nil {
		return MutationResult{}, err
	}
	input["id"] = encodedID
	return s.Create(ctx, CreateRequest{Principal: request.Principal, RequestID: request.RequestID, Collection: request.Collection, Input: input, RuleContext: request.RuleContext})
}
