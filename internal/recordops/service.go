package recordops

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/passwordfield"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"io"
	"log/slog"
	"strings"
	"time"
)

const (
	maximumIfMatchBytes   = 1024
	maximumEntityTags     = 8
	outboxEnvelopeVersion = 1
)

// Service is the single supported writer for dynamic records. Query compilation
// remains in package query, while this type owns every transaction-level
// invariant around identity, revisions, audit, outbox, and replay.
type Service struct {
	pool          *database.Pool
	schemas       *schema.Service
	reader        *query.Service
	logger        *slog.Logger
	recorder      observability.Recorder
	random        io.Reader
	members       *membershipWriterProvider
	hooks         []MutationHook
	validators    []TransactionValidator
	identities    *recordidentity.Service
	passwordSlots chan struct{}
	hashPassword  func(string) (string, error)
}

// WithTransaction binds service operations to an already admitted PostgreSQL
// transaction. The caller owns commit or rollback and must not retain ctx.
func WithTransaction(ctx context.Context, tx pgx.Tx) context.Context {
	return database.WithTransaction(ctx, tx)
}

// A nil runtime is not a disabled membership: the writer provider registers
// one on the first mutation, so a service built without the application's
// heartbeating runtime still claims a durable writer lease of the same release
// generation before it writes.
func NewService(
	pool *database.Pool,
	schemas *schema.Service,
	cursorSecret []byte,
	logger *slog.Logger,
	recorder observability.Recorder,
	runtime *membership.Runtime,
) *Service {
	return &Service{
		pool: pool, schemas: schemas,
		reader: query.NewService(pool, schemas, cursorSecret, logger, recorder),
		logger: logger, recorder: recorder, random: rand.Reader,
		members:       newMembershipWriterProvider(pool, runtime),
		identities:    recordidentity.New(rand.Reader),
		passwordSlots: make(chan struct{}, 2), hashPassword: passwordfield.Hash,
	}
}

func (s *Service) Create(ctx context.Context, request CreateRequest) (result MutationResult, err error) {
	ctx, hooks := s.hookContext(ctx)
	defer hooks.finishOperation(ctx, &err, false)
	operationStarted := time.Now()
	relationOperation := false
	defer s.finishRelationRecordOperation(ctx, observability.OperationRelationWrite, operationStarted, &err, &relationOperation)
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return MutationResult{}, err
	}
	canonicalRequest, err := canonicalInput(request.Input)
	if err != nil {
		return MutationResult{}, err
	}
	requestHash := recordartifact.Digest("pgbase-create-request-v1", []byte(request.Collection), canonicalRequest)
	if len(request.IdempotencyContext) > 0 && request.ID != uuid.Nil {
		requestHash = recordartifact.Digest("pgbase-create-request-v1", []byte(request.Collection), canonicalRequest, request.ID[:], request.IdempotencyContext)
	} else if len(request.IdempotencyContext) > 0 {
		requestHash = recordartifact.Digest("pgbase-create-request-v1", []byte(request.Collection), canonicalRequest, request.IdempotencyContext)
	} else if request.ID != uuid.Nil {
		requestHash = recordartifact.Digest("pgbase-create-request-v1", []byte(request.Collection), canonicalRequest, request.ID[:])
	}
	compatibility := CompatibilityNone
	var keyHash []byte
	if request.IdempotencyKey == "" {
		compatibility = CompatibilityMissingIdempotencyKey
	} else {
		if !validIdempotencyKey(request.IdempotencyKey) {
			return MutationResult{}, &Error{Code: CodeInvalidIdempotencyKey}
		}
		digest := recordartifact.Digest("pgbase-idempotency-key-v1", []byte(request.IdempotencyKey))
		keyHash = digest[:]
	}
	recordID := request.ID
	eventID, err := uuid.NewV7()
	if err != nil {
		return MutationResult{}, fmt.Errorf("generate record event id: %w", err)
	}
	validator, err := s.newValidator()
	if err != nil {
		return MutationResult{}, err
	}
	membershipWriter, err := s.members.writer(ctx)
	if err != nil {
		return MutationResult{}, unavailableMembership(err)
	}
	_, borrowedCreate, _ := s.pool.BorrowedTransaction(ctx)
	var idempotencyLock *int64
	if len(keyHash) > 0 {
		lock := advisoryLockKey(request.Principal, []byte(request.Collection), keyHash)
		idempotencyLock = &lock
	}
	err = s.createTx(ctx, request.Collection, idempotencyLock, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withWritePolicies(ctx, tx, request.Principal)
		if collection.IsView() {
			return recordaccess.ErrUnsupported
		}
		if err := rejectHiddenInput(collection, request.Principal, request.Input); err != nil {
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
		createFence, err := membershipWriter.LockCreate(ctx, tx, collection.ID)
		if err != nil {
			return transactionalMembership(err)
		}
		if len(keyHash) > 0 {
			if err := lockCollectionMutation(ctx, tx, collection.ID); err != nil {
				return err
			}
			replayed, found, err := findIdempotentCreate(ctx, tx, request.Principal, collection.ID, keyHash, requestHash[:])
			if err != nil {
				return err
			}
			if found {
				recordID = replayed.InternalID
				if request.Principal.Kind != PrincipalAdministrator {
					if err := authorizeStoredRelationTargets(ctx, tx, catalog, collection, request.Principal, replayed.Record.Data, request.RuleContext); err != nil {
						return err
					}
					replayInput, err := generatedReplayInput(collection, resolvedInput, replayed.Record.Data)
					if err != nil {
						return err
					}
					requestContext := mutationRuleContext(collection, replayInput, nil, request.RuleContext)
					if err := authorizeUserRecordOperationWithRequest(ctx, tx, catalog, collection, request.Principal, recordID, "create", &requestContext); err != nil {
						return err
					}
				}
				result = replayed
				if batched, _ := ctx.Value(batchMutationKey{}).(bool); !batched {
					batch := BatchRequest{Principal: request.Principal, RequestID: request.RequestID, Operations: []BatchOperation{{Create: &request}}}
					if err := s.validateTransaction(ctx, tx, batch, []MutationResult{result}); err != nil {
						return err
					}
					publicReplay := replayed.publicRecord
					if publicReplay == nil {
						publicReplay = cloneRecordData(replayed.Record.Data)
						if err := s.projectRecordIdentity(ctx, tx, catalog, collection, publicReplay); err != nil {
							return err
						}
					}
					result.Record.Data = publicReplay
					projectMutationResult(collection, request.Principal, &result)
				}
				return nil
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
		if len(keyHash) == 0 {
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
		if err := relations.Lock(ctx, tx, recordID); err != nil {
			return normalizeRelationLockError(ctx, tx, catalog, collection, request.Principal, relations, request.RuleContext, err)
		}
		if err := authorizeRelationTargets(ctx, tx, catalog, collection, request.Principal, relations, request.RuleContext); err != nil {
			return err
		}
		data, err := query.EncodeRecord(collection, tx.QueryRow(ctx, statement.SQL, statement.Args...))
		if err != nil {
			return query.NormalizeRecordError(err)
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
		createRuleStable := !borrowedCreate && len(keyHash) == 0 && !hasRelationFields(collection)
		if err := createFence.RecordCreated(ctx, recordID); err != nil {
			return transactionalMembership(err)
		}
		if err := relations.Store(ctx, tx, recordID, data); err != nil {
			return normalizeRelationError(err)
		}
		if err := authorizeStoredRelationTargets(ctx, tx, catalog, collection, request.Principal, data, request.RuleContext); err != nil {
			return err
		}
		if err := schema.ValidateRecordSize(data); err != nil {
			return err
		}
		digest, err := recordartifact.SchemaDigest(collection)
		if err != nil {
			return err
		}
		etag := recordartifact.RevisionETag(collection.ID, recordID, digest, validator)
		// The record owner and idempotency receipt follow the artifacts in the
		// same pipelined round trip; neither consumes a result of the other.
		if err := commitMutationThen(ctx, tx, catalog, request.Principal, request.RequestID, requestHash[:], func(pipeline *writePipeline) error {
			if request.Principal.Kind == PrincipalUser {
				pipeline.queue(`INSERT INTO pgbase_meta.record_owners(collection_id, record_id, user_id) VALUES ($1,$2,$3)`, nil, collection.ID, recordID, request.Principal.ID)
			}
			if len(keyHash) > 0 {
				publicData := cloneRecordData(data)
				if err := s.projectRecordIdentity(ctx, tx, catalog, collection, publicData); err != nil {
					return err
				}
				receiptData := cloneRecordData(data)
				receiptData["__pgbase_public_record"] = publicData
				body, err := json.Marshal(receiptData)
				if err != nil {
					return err
				}
				queueIdempotentCreate(pipeline, request.Principal, collection.ID, keyHash,
					requestHash[:], recordID, eventID, body, etag)
			}
			return nil
		}, artifactBatch{
			collection: collection, operation: "create",
			schemaVersion: catalog.Version, schemaDigest: digest,
			rows: []artifactRow{{
				eventID: eventID, recordID: recordID, newVersion: 1,
				newETag: etag, changedFields: committedUserFields(collection), changes: data,
				idempotencyKeyHash: keyHash, compatibility: compatibility, validator: validator,
				requestContext: &requestContext,
			}},
			ruleChecked: createRuleStable,
		}); err != nil {
			return err
		}
		result = MutationResult{
			Record:  &Record{Data: data, ETag: etag, Version: 1},
			EventID: eventID, InternalID: recordID, Compatibility: compatibility,
		}
		if batched, _ := ctx.Value(batchMutationKey{}).(bool); !batched {
			request := BatchRequest{Principal: request.Principal, RequestID: request.RequestID, Operations: []BatchOperation{{Create: &request}}}
			if err := s.validateTransaction(ctx, tx, request, []MutationResult{result}); err != nil {
				return err
			}
			publicData := cloneRecordData(data)
			if err := s.projectRecordIdentity(ctx, tx, catalog, collection, publicData); err != nil {
				return err
			}
			result.Record.Data = publicData
			projectMutationResult(collection, request.Principal, &result)
		}
		return nil
	})
	if err != nil {
		return MutationResult{}, membershipBoundaryError(err)
	}
	return result, nil
}

func (s *Service) Update(ctx context.Context, request UpdateRequest) (result MutationResult, err error) {
	ctx, hooks := s.hookContext(ctx)
	defer hooks.finishOperation(ctx, &err, false)
	operationStarted := time.Now()
	relationOperation := false
	defer s.finishRelationRecordOperation(ctx, observability.OperationRelationWrite, operationStarted, &err, &relationOperation)
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return MutationResult{}, err
	}
	// An owned transaction resolves the ID after EnsureCurrent pins the schema;
	// a separate catalog transaction would add a commit that waits for WAL flush.
	_, borrowed, _ := s.pool.BorrowedTransaction(ctx)
	deferredID, requestedID := !borrowed, request.ID
	if borrowed {
		resolvedID, err := s.resolveRecordID(ctx, request.Collection, request.ID, request.PublicID)
		if err != nil {
			return MutationResult{}, err
		}
		request.ID = resolvedID
	}
	canonicalRequest, err := canonicalInput(request.Input)
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, err)
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, fmt.Errorf("generate record event id: %w", err))
	}
	validator, err := s.newValidator()
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, err)
	}
	membershipWriter, err := s.members.writer(ctx)
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, unavailableMembership(err))
	}
	compatibility := CompatibilityNone
	if !request.IfMatch.Present {
		compatibility = CompatibilityLastWriteWins
	}

	err = s.updateTx(ctx, request.Collection, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withWritePolicies(ctx, tx, request.Principal)
		if deferredID {
			resolvedID, err := s.resolveRecordIDInCatalog(ctx, tx, catalog, request.Collection, requestedID, request.PublicID)
			if err != nil {
				return err
			}
			request.ID = resolvedID
		}
		inputHash := recordartifact.Digest("pgbase-update-request-v1", []byte(request.Collection), request.ID[:], canonicalRequest)
		if len(request.SidecarContext) != 0 {
			inputHash = recordartifact.Digest("pgbase-update-request-v1", []byte(request.Collection), request.ID[:], canonicalRequest, request.SidecarContext)
		}
		if collection.IsView() {
			return recordaccess.ErrUnsupported
		}
		if err := rejectHiddenInput(collection, request.Principal, request.Input); err != nil {
			return err
		}
		if err := relation.LockMutationCollections(ctx, tx, collection, request.Input); err != nil {
			return normalizeRelationError(err)
		}
		if request.Principal.Kind != PrincipalAdministrator {
			for _, field := range collection.Fields {
				if field.Type != schema.TypePassword {
					continue
				}
				if _, present := request.Input[field.Name]; !present {
					continue
				}
				if err := authorizeWriteSubject(ctx, tx, collection.AccessCollectionID(), request.Principal, "update"); err != nil {
					return err
				}
				if request.Principal.Kind != identity.Service {
					rules, err := loadWriteRules(ctx, tx, collection.AccessCollectionID(), request.Principal)
					if err != nil {
						return err
					}
					// Generated values affect request rules; evaluate dynamic rules after generation.
					if rules.Update.Op == "" {
						return accessrule.ErrInvalid
					}
					if rules.Update.Op == "deny" {
						return query.ErrRecordNotFound
					}
				}
				break
			}
		}
		mutationSeed, err := s.prepareGeneratedFields(ctx, tx, collection, request.Input, false)
		if err != nil {
			return err
		}
		if err := validateModifierInput(collection, mutationSeed); err != nil {
			return err
		}
		if _, err := membershipWriter.Begin(ctx, tx); err != nil {
			return transactionalMembership(err)
		}
		before, err := readRecord(ctx, tx, collection, request.ID, true)
		if err != nil {
			return err
		}
		bindings, err := bindRecordRelations(catalog, collection)
		if err != nil {
			return err
		}
		if bindings != nil && bindings.HasMultiple() {
			if err := bindings.Hydrate(ctx, tx, []uuid.UUID{request.ID}, map[uuid.UUID]map[string]any{request.ID: before}); err != nil {
				return normalizeRelationError(err)
			}
		}
		modifierBefore := cloneRecordData(before)
		if err := s.projectRecordIdentity(ctx, tx, catalog, collection, modifierBefore); err != nil {
			return err
		}
		mutationInput, err := resolveInputModifiers(collection, mutationSeed, modifierBefore)
		if err != nil {
			return err
		}
		mutationInput, err = s.resolveRelationIdentities(ctx, tx, catalog, collection, request.Principal, mutationInput)
		if err != nil {
			return err
		}
		relationOperation = inputTouchesRelationField(collection, mutationInput)
		relations, err := prepareRelationWrite(catalog, collection, relation.PatchWrite, mutationInput)
		if err != nil {
			return err
		}
		var statement query.Statement
		if len(request.SidecarFields) != 0 {
			statement, err = query.CompileUpdateWithSidecar(collection, request.ID, relations.Scalar())
		} else {
			statement, err = query.CompileUpdate(collection, request.ID, relations.Scalar())
		}
		if err != nil {
			return err
		}
		if err := relations.Lock(ctx, tx, request.ID); err != nil {
			return normalizeRelationLockError(ctx, tx, catalog, collection, request.Principal, relations, request.RuleContext, err)
		}
		if err := authorizeRelationTargets(ctx, tx, catalog, collection, request.Principal, relations, request.RuleContext); err != nil {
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

		after, err := query.EncodeRecord(collection, tx.QueryRow(ctx, statement.SQL, statement.Args...))
		if err != nil {
			return query.NormalizeRecordError(err)
		}
		if err := relations.Store(ctx, tx, request.ID, after); err != nil {
			return normalizeRelationError(err)
		}
		if err := authorizeStoredRelationTargets(ctx, tx, catalog, collection, request.Principal, after, request.RuleContext); err != nil {
			return err
		}
		if err := schema.ValidateRecordSize(after); err != nil {
			return err
		}
		newVersion := previousVersion + 1
		newETag := recordartifact.RevisionETag(collection.ID, request.ID, digest, validator)
		if err := commitMutation(ctx, tx, catalog, request.Principal, request.RequestID, inputHash[:], artifactBatch{
			collection: collection, operation: "update",
			schemaVersion: catalog.Version, schemaDigest: digest,
			rows: []artifactRow{{
				eventID: eventID, recordID: request.ID,
				previousVersion: &previousVersion, newVersion: newVersion,
				previousETag: previousETag, newETag: newETag,
				changedFields: mutationChangedFields(mutationInput, request.SidecarFields), changes: after,
				compatibility: compatibility, validator: validator,
				requestContext: &requestContext,
			}},
		}); err != nil {
			return err
		}
		result = MutationResult{
			Record:  &Record{Data: after, ETag: newETag, Version: newVersion},
			EventID: eventID, InternalID: request.ID, Compatibility: compatibility,
		}
		if batched, _ := ctx.Value(batchMutationKey{}).(bool); !batched {
			request := BatchRequest{Principal: request.Principal, RequestID: request.RequestID, Operations: []BatchOperation{{Update: &request}}}
			if err := s.validateTransaction(ctx, tx, request, []MutationResult{result}); err != nil {
				return err
			}
			publicData := cloneRecordData(after)
			if err := s.projectRecordIdentity(ctx, tx, catalog, collection, publicData); err != nil {
				return err
			}
			result.Record.Data = publicData
			projectMutationResult(collection, request.Principal, &result)
		}
		return nil
	})
	if err != nil {
		return MutationResult{}, membershipBoundaryError(err)
	}
	return result, nil
}

func (s *Service) Delete(ctx context.Context, request DeleteRequest) (result MutationResult, err error) {
	ctx, hooks := s.hookContext(ctx)
	defer hooks.finishOperation(ctx, &err, false)
	operationStarted := time.Now()
	relationOperation := false
	defer s.finishRelationRecordOperation(ctx, observability.OperationRelationDelete, operationStarted, &err, &relationOperation)
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return MutationResult{}, err
	}
	// See Update: an owned transaction resolves the ID after EnsureCurrent.
	_, borrowed, _ := s.pool.BorrowedTransaction(ctx)
	deferredID, requestedID := !borrowed, request.ID
	if borrowed {
		resolvedID, err := s.resolveRecordID(ctx, request.Collection, request.ID, request.PublicID)
		if err != nil {
			return MutationResult{}, err
		}
		request.ID = resolvedID
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, fmt.Errorf("generate record event id: %w", err))
	}
	compatibility := CompatibilityNone
	if !request.IfMatch.Present {
		compatibility = CompatibilityLastWriteWins
	}
	identityCache := newDeleteArtifactIdentityCache(eventID)
	membershipWriter, err := s.members.writer(ctx)
	if err != nil {
		return MutationResult{}, s.recordIDErrorFirst(ctx, deferredID, request.Collection, requestedID, request.PublicID, unavailableMembership(err))
	}

	err = s.deleteTx(ctx, request.Collection, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withWritePolicies(ctx, tx, request.Principal)
		if deferredID {
			resolvedID, err := s.resolveRecordIDInCatalog(ctx, tx, catalog, request.Collection, requestedID, request.PublicID)
			if err != nil {
				return err
			}
			request.ID = resolvedID
		}
		inputHash := recordartifact.Digest("pgbase-delete-request-v1", []byte(request.Collection), request.ID[:])
		if collection.IsView() {
			return recordaccess.ErrUnsupported
		}
		if err := authorizeUserRecordOperationWithRequest(ctx, tx, catalog, collection, request.Principal, request.ID, "delete", request.RuleContext); err != nil {
			return err
		}
		relationOperation = collectionParticipatesInRelations(catalog, collection)
		writeFence, err := membershipWriter.Begin(ctx, tx)
		if err != nil {
			return transactionalMembership(err)
		}
		var operationErr error
		result, operationErr = s.deleteGraphInTransaction(
			ctx, tx, catalog, collection, request, identityCache, inputHash, compatibility, writeFence,
		)
		return operationErr
	})
	if err != nil {
		return MutationResult{}, membershipBoundaryError(err)
	}
	return result, nil
}

func (s *Service) validateRequest(ctx context.Context, principal Principal, requestID string) error {
	if s == nil || s.pool == nil || s.schemas == nil || s.reader == nil || s.random == nil {
		return errors.New("record operation service is unavailable")
	}
	if !principal.Valid() {
		return &Error{Code: CodeInvalidPrincipal}
	}
	if !validRequestID(requestID) {
		return &Error{Code: CodeInvalidRequest}
	}
	_, _, err := s.pool.BorrowedTransaction(ctx)
	return err
}

func validRequestID(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z') && !(character >= 'A' && character <= 'Z') &&
			!(character >= '0' && character <= '9') && character != '_' && character != '-' {
			return false
		}
	}
	return true
}

func validIdempotencyKey(value string) bool {
	if len(value) < 16 || len(value) > 128 {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if !(character >= 'a' && character <= 'z') && !(character >= 'A' && character <= 'Z') &&
			!(character >= '0' && character <= '9') && character != '.' && character != '_' &&
			character != '~' && character != '-' {
			return false
		}
	}
	return true
}

func validateEntityTagSet(tags EntityTagSet) error {
	if !tags.Present {
		if tags.Any || len(tags.Values) != 0 {
			return &Error{Code: CodeInvalidPrecondition}
		}
		return nil
	}
	if tags.Any {
		if len(tags.Values) != 0 {
			return &Error{Code: CodeInvalidPrecondition}
		}
		return nil
	}
	if len(tags.Values) == 0 || len(tags.Values) > maximumEntityTags {
		return &Error{Code: CodeInvalidPrecondition}
	}
	total := 0
	for _, tag := range tags.Values {
		total += len(tag)
		if total > maximumIfMatchBytes || !validEntityTag(tag) {
			return &Error{Code: CodeInvalidPrecondition}
		}
	}
	return nil
}

func validEntityTag(tag string) bool {
	if strings.HasPrefix(tag, "W/") {
		tag = tag[2:]
	}
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for index := 1; index < len(tag)-1; index++ {
		character := tag[index]
		if character == 0x21 || (character >= 0x23 && character <= 0x7e) || character >= 0x80 {
			continue
		}
		return false
	}
	return true
}

func (tags EntityTagSet) matches(current string) bool {
	if tags.Any {
		return true
	}
	for _, candidate := range tags.Values {
		if !strings.HasPrefix(candidate, "W/") && candidate == current {
			return true
		}
	}
	return false
}

func (s *Service) newValidator() ([]byte, error) {
	validator := make([]byte, 32)
	if _, err := io.ReadFull(s.random, validator); err != nil {
		return nil, fmt.Errorf("generate record validator: %w", err)
	}
	return validator, nil
}

func (s *Service) record(ctx context.Context, event observability.Event) {
	if s != nil && s.recorder != nil {
		s.recorder.Record(ctx, event)
	}
}
