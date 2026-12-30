package recordops

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (s *Service) Update(ctx context.Context, request UpdateRequest) (result MutationResult, err error) {
	ctx, hooks := s.hookContext(ctx)
	defer hooks.finishOperation(ctx, &err, false)
	operationStarted := time.Now()
	relationOperation := false
	defer s.finishRelationRecordOperation(ctx, observability.OperationRelationWrite, operationStarted, &err, &relationOperation)
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return MutationResult{}, err
	}
	target, err := s.prepareMutationTarget(ctx, request.Collection, request.ID, request.PublicID)
	if err != nil {
		return MutationResult{}, err
	}
	canonicalRequest, err := canonicalInput(request.Input)
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, target, err)
	}
	meta, err := s.prepareWrite(ctx)
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, target, err)
	}
	compatibility := request.IfMatch.compatibility()
	err = s.updateTx(ctx, request.Collection, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withWritePolicies(ctx, tx, request.Principal)
		id, err := s.resolveMutationTarget(ctx, tx, catalog, target)
		if err != nil {
			return err
		}
		request.ID = id
		parts := [][]byte{[]byte(request.Collection), request.ID[:], canonicalRequest}
		if len(request.SidecarContext) > 0 {
			parts = append(parts, request.SidecarContext)
		}
		inputHash := recordartifact.Digest("pgbase-update-request-v1", parts...)
		write := recordWrite{
			service: s, tx: tx, catalog: catalog, collection: collection,
			principal: request.Principal, requestID: request.RequestID, rules: request.RuleContext,
		}
		if err := write.checkInput(request.Input); err != nil {
			return err
		}
		if err := relation.LockMutationCollections(ctx, tx, collection, request.Input); err != nil {
			return normalizeRelationError(err)
		}
		if err := write.checkPasswordUpdate(ctx, request.Input); err != nil {
			return err
		}
		mutationSeed, err := s.prepareGeneratedFields(ctx, tx, collection, request.Input, false)
		if err != nil {
			return err
		}
		if err := validateModifierInput(collection, mutationSeed); err != nil {
			return err
		}
		if _, err := meta.writer.Begin(ctx, tx); err != nil {
			return transactionalMembership(err)
		}
		before, mutationInput, err := write.resolvePatch(ctx, request.ID, mutationSeed)
		if err != nil {
			return err
		}
		relationOperation = inputTouchesRelationField(collection, mutationInput)
		relations, err := prepareRelationWrite(catalog, collection, relation.PatchWrite, mutationInput)
		if err != nil {
			return err
		}
		statement, err := query.CompileUpdate(collection, request.ID, relations.Scalar())
		if err != nil {
			return err
		}
		if err := write.lockRelations(ctx, relations, request.ID); err != nil {
			return err
		}
		requestContext := mutationRuleContext(collection, mutationInput, before, request.RuleContext)
		if err := authorizeUserRecordOperationWithRequest(ctx, tx, catalog, collection, request.Principal, request.ID, "update", &requestContext); err != nil {
			return err
		}
		if err := validateEntityTagSet(request.IfMatch); err != nil {
			return err
		}
		if err := relations.Snapshot(ctx, tx, request.ID, before); err != nil {
			return normalizeRelationError(err)
		}
		digest, err := recordartifact.SchemaDigest(collection)
		if err != nil {
			return err
		}
		previousVersion, previousValidator, revisionPresent, err := recordartifact.ReadRevision(ctx, tx, collection.ID, request.ID)
		if err != nil {
			return err
		}
		previousETag, err := recordartifact.ETag(collection.ID, request.ID, digest, before, previousValidator, revisionPresent)
		if err != nil {
			return err
		}
		if request.IfMatch.Present && !request.IfMatch.matches(previousETag) {
			return &Error{Code: CodePreconditionFailed, CurrentETag: previousETag}
		}

		after, err := write.writeRow(ctx, statement)
		if err != nil {
			return err
		}
		if err := write.storeRelations(ctx, relations, request.ID, after); err != nil {
			return err
		}
		newVersion := previousVersion + 1
		newETag := recordartifact.RevisionETag(collection.ID, request.ID, digest, meta.validator)
		if err := commitMutation(ctx, tx, catalog, request.Principal, request.RequestID, inputHash[:], artifactBatch{
			collection: collection, operation: "update",
			schemaVersion: catalog.Version, schemaDigest: digest,
			rows: []artifactRow{{
				eventID: meta.eventID, recordID: request.ID,
				previousVersion: &previousVersion, newVersion: newVersion,
				previousETag: previousETag, newETag: newETag,
				changedFields: sortedInputFields(mutationInput, request.SidecarFields...), changes: after,
				compatibility: compatibility, validator: meta.validator,
				requestContext: &requestContext,
			}},
		}); err != nil {
			return err
		}
		result = MutationResult{
			Record:  &Record{Data: after, ETag: newETag, Version: newVersion},
			EventID: meta.eventID, InternalID: request.ID, Compatibility: compatibility,
		}
		return write.finish(ctx, BatchOperation{Update: &request}, &result)
	})
	if err != nil {
		return MutationResult{}, membershipBoundaryError(err)
	}
	return result, nil
}

// Reject unavailable password writes before doing expensive hashing. Dynamic
// authorization still uses the generated request and locked preimage later.
func (w *recordWrite) checkPasswordUpdate(ctx context.Context, input map[string]json.RawMessage) error {
	if w.principal.Kind == PrincipalAdministrator {
		return nil
	}
	for _, field := range w.collection.Fields {
		if field.Type != schema.TypePassword {
			continue
		}
		if _, present := input[field.Name]; !present {
			continue
		}
		id := w.collection.AccessCollectionID()
		if err := authorizeWriteSubject(ctx, w.tx, id, w.principal, "update"); err != nil {
			return err
		}
		if w.principal.Kind == identity.Service {
			return nil
		}
		rules, err := loadWriteRules(ctx, w.tx, id, w.principal)
		if err != nil {
			return err
		}
		switch rules.Update.Op {
		case "":
			return accessrule.ErrInvalid
		case "deny":
			return query.ErrRecordNotFound
		}
		return nil
	}
	return nil
}

// Resolve modifiers against a public-ID copy of the locked row. Keep the
// original with internal IDs for authorization, revisions and relation writes.
func (w *recordWrite) resolvePatch(ctx context.Context, id uuid.UUID, seed map[string]json.RawMessage) (map[string]any, map[string]json.RawMessage, error) {
	before, err := readRecord(ctx, w.tx, w.collection, id, true)
	if err != nil {
		return nil, nil, err
	}
	bindings, err := bindRecordRelations(w.catalog, w.collection)
	if err != nil {
		return nil, nil, err
	}
	if bindings != nil && bindings.HasMultiple() {
		if err := bindings.Hydrate(ctx, w.tx, []uuid.UUID{id}, map[uuid.UUID]map[string]any{id: before}); err != nil {
			return nil, nil, normalizeRelationError(err)
		}
	}
	public := cloneRecordData(before)
	if err := w.service.projectRecordIdentity(ctx, w.tx, w.catalog, w.collection, public); err != nil {
		return nil, nil, err
	}
	input, err := resolveInputModifiers(w.collection, seed, public)
	if err != nil {
		return nil, nil, err
	}
	input, err = w.service.resolveRelationIdentities(ctx, w.tx, w.catalog, w.collection, w.principal, input)
	if err != nil {
		return nil, nil, err
	}
	return before, input, nil
}
