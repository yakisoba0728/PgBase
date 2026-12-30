package recordops

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (s *Service) Create(ctx context.Context, request CreateRequest) (result MutationResult, err error) {
	ctx, hooks := s.hookContext(ctx)
	defer hooks.finishOperation(ctx, &err, false)
	operationStarted := time.Now()
	relationOperation := false
	defer s.finishRelationRecordOperation(ctx, observability.OperationRelationWrite, operationStarted, &err, &relationOperation)
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return MutationResult{}, err
	}
	receipt, err := prepareCreateReceipt(request)
	if err != nil {
		return MutationResult{}, err
	}
	meta, err := s.prepareWrite(ctx)
	if err != nil {
		return MutationResult{}, err
	}
	_, borrowedCreate, _ := s.pool.BorrowedTransaction(ctx)
	recordID := request.ID
	err = s.createTx(ctx, request.Collection, receipt.lock, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withWritePolicies(ctx, tx, request.Principal)
		write := recordWrite{
			service: s, tx: tx, catalog: catalog, collection: collection,
			principal: request.Principal, requestID: request.RequestID, rules: request.RuleContext,
		}
		if err := write.checkInput(request.Input); err != nil {
			return err
		}
		recordInput, requestedID, requestedPublicID, err := recordIdentityInput(collection, request.Input, recordID)
		if err != nil {
			return err
		}
		recordID = requestedID
		if recordID == uuid.Nil {
			recordID, err = uuid.NewV7()
			if err != nil {
				return fmt.Errorf("generate record id: %w", err)
			}
		}
		if err := authorizeUserRecordOperation(ctx, tx, catalog, collection, request.Principal, uuid.Nil); err != nil {
			return err
		}
		resolvedInput, err := resolveInputModifiers(collection, recordInput, modifierCreateValues(collection))
		if err != nil {
			return err
		}
		relationOperation = inputTouchesRelationField(collection, resolvedInput)
		createFence, err := meta.writer.LockCreate(ctx, tx, collection.ID)
		if err != nil {
			return transactionalMembership(err)
		}
		if receipt.lock != nil {
			if err := lockCollectionMutation(ctx, tx, collection.ID); err != nil {
				return err
			}
			replayed, found, err := findIdempotentCreate(ctx, tx, request.Principal, collection.ID, receipt.keyHash, receipt.requestHash[:])
			if err != nil {
				return err
			}
			if found {
				recordID = replayed.InternalID
				if err := write.authorizeReplay(ctx, resolvedInput, replayed); err != nil {
					return err
				}
				result = replayed
				return write.finish(ctx, BatchOperation{Create: &request}, &result)
			}
		}
		if _, err := s.identities.Reserve(ctx, tx, collection, recordID, requestedPublicID); err != nil {
			return normalizeIdentityMutationError(err)
		}
		mutationInput, err := s.prepareGeneratedFields(ctx, tx, collection, resolvedInput, true)
		if err != nil {
			return err
		}
		mutationInput, err = s.resolveRelationIdentities(ctx, tx, catalog, collection, request.Principal, mutationInput)
		if err != nil {
			return err
		}
		if receipt.lock == nil {
			if err := lockCollectionMutation(ctx, tx, collection.ID); err != nil {
				return err
			}
		}
		if err := createFence.Reserve(ctx); err != nil {
			return transactionalMembership(err)
		}
		relations, err := prepareRelationWrite(catalog, collection, relation.CreateWrite, mutationInput)
		if err != nil {
			return err
		}
		statement, err := query.CompileInsert(collection, relations.Scalar(), recordID)
		if err != nil {
			return err
		}
		if err := write.lockRelations(ctx, relations, recordID); err != nil {
			return err
		}
		data, err := write.writeRow(ctx, statement)
		if err != nil {
			return err
		}
		requestContext := mutationRuleContext(collection, mutationInput, nil, request.RuleContext)
		if err := authorizeUserRecordOperationWithRequest(ctx, tx, catalog, collection, request.Principal, recordID, "create", &requestContext); err != nil {
			return err
		}
		// commitMutation would evaluate this same create rule again for the same
		// row and request. An owned attempt without an idempotency key runs in
		// Repeatable Read, so concurrent commits stay invisible, and on a
		// collection without relation fields the only writes in between are the
		// membership sidecars, which no rule can reference. The second
		// evaluation could not differ, so it is skipped.
		createRuleStable := !borrowedCreate && receipt.lock == nil && !hasRelationFields(collection)
		if err := createFence.RecordCreated(ctx, recordID); err != nil {
			return transactionalMembership(err)
		}
		if err := write.storeRelations(ctx, relations, recordID, data); err != nil {
			return err
		}
		digest, err := recordartifact.SchemaDigest(collection)
		if err != nil {
			return err
		}
		etag := recordartifact.RevisionETag(collection.ID, recordID, digest, meta.validator)
		created := MutationResult{
			Record:  &Record{Data: data, ETag: etag, Version: 1},
			EventID: meta.eventID, InternalID: recordID, Compatibility: receipt.compatibility,
		}
		// Queue ownership and the receipt after the artifacts in the same round trip.
		if err := commitMutationThen(ctx, tx, catalog, request.Principal, request.RequestID, receipt.requestHash[:], func(pipeline *writePipeline) error {
			return write.queueCreateSidecars(ctx, pipeline, receipt, created)
		}, artifactBatch{
			collection: collection, operation: "create",
			schemaVersion: catalog.Version, schemaDigest: digest,
			rows: []artifactRow{{
				eventID: meta.eventID, recordID: recordID, newVersion: 1,
				newETag: etag, changedFields: committedUserFields(collection), changes: data,
				idempotencyKeyHash: receipt.keyHash, compatibility: receipt.compatibility, validator: meta.validator,
				requestContext: &requestContext,
			}},
			ruleChecked: createRuleStable,
		}); err != nil {
			return err
		}
		result = created
		return write.finish(ctx, BatchOperation{Create: &request}, &result)
	})
	if err != nil {
		return MutationResult{}, membershipBoundaryError(err)
	}
	return result, nil
}

// Authorize replay with the committed generated values. The current rules
// still apply, even though a replay performs no record write.
func (w *recordWrite) authorizeReplay(ctx context.Context, input map[string]json.RawMessage, result MutationResult) error {
	if w.principal.Kind == PrincipalAdministrator {
		return nil
	}
	if err := authorizeStoredRelationTargets(ctx, w.tx, w.catalog, w.collection, w.principal, result.Record.Data, w.rules); err != nil {
		return err
	}
	replayed, err := generatedReplayInput(w.collection, input, result.Record.Data)
	if err != nil {
		return err
	}
	request := mutationRuleContext(w.collection, replayed, nil, w.rules)
	return authorizeUserRecordOperationWithRequest(ctx, w.tx, w.catalog, w.collection, w.principal, result.InternalID, "create", &request)
}

func (w *recordWrite) queueCreateSidecars(ctx context.Context, pipeline *writePipeline, receipt createReceipt, created MutationResult) error {
	if w.principal.Kind == PrincipalUser {
		pipeline.queue(`INSERT INTO pgbase_meta.record_owners(collection_id, record_id, user_id) VALUES ($1,$2,$3)`, nil, w.collection.ID, created.InternalID, w.principal.ID)
	}
	if receipt.lock == nil {
		return nil
	}
	public, err := w.service.publicMutationData(ctx, w.tx, w.catalog, w.collection, created)
	if err != nil {
		return err
	}
	data := cloneRecordData(created.Record.Data)
	data["__pgbase_public_record"] = public
	body, err := json.Marshal(data)
	if err != nil {
		return err
	}
	queueIdempotentCreate(pipeline, w.principal, w.collection.ID, receipt.keyHash, receipt.requestHash[:],
		created.InternalID, created.EventID, body, created.Record.ETag)
	return nil
}
