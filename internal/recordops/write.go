package recordops

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Write identities and the membership writer must survive transaction retries.
// Acquire the writer before pinning the catalog so initial registration cannot
// wait on this operation's own schema lock.
type writeMetadata struct {
	eventID   uuid.UUID
	validator []byte
	writer    membership.Writer
}

func (s *Service) prepareWrite(ctx context.Context) (writeMetadata, error) {
	eventID, err := uuid.NewV7()
	if err != nil {
		return writeMetadata{}, fmt.Errorf("generate record event id: %w", err)
	}
	validator, err := s.newValidator()
	if err != nil {
		return writeMetadata{}, err
	}
	writer, err := s.members.writer(ctx)
	if err != nil {
		return writeMetadata{}, unavailableMembership(err)
	}
	return writeMetadata{eventID: eventID, validator: validator, writer: writer}, nil
}

// A recordWrite is scoped to one attempt, including its pinned catalog and
// request policy. Creates and patches use the same relation and response
// boundaries but acquire their source and membership locks in different orders.
type recordWrite struct {
	service    *Service
	tx         pgx.Tx
	catalog    schema.Catalog
	collection schema.Collection
	principal  Principal
	requestID  string
	rules      *accessrule.RequestContext
}

func (w *recordWrite) checkInput(input map[string]json.RawMessage) error {
	if w.collection.IsView() {
		return recordaccess.ErrUnsupported
	}
	return rejectHiddenInput(w.collection, w.principal, input)
}

func (w *recordWrite) lockRelations(ctx context.Context, relations *relation.Write, id uuid.UUID) error {
	if err := relations.Lock(ctx, w.tx, id); err != nil {
		return normalizeRelationLockError(ctx, w.tx, w.catalog, w.collection, w.principal, relations, w.rules, err)
	}
	return authorizeRelationTargets(ctx, w.tx, w.catalog, w.collection, w.principal, relations, w.rules)
}

func (w *recordWrite) storeRelations(ctx context.Context, relations *relation.Write, id uuid.UUID, data map[string]any) error {
	if err := relations.Store(ctx, w.tx, id, data); err != nil {
		return normalizeRelationError(err)
	}
	if err := authorizeStoredRelationTargets(ctx, w.tx, w.catalog, w.collection, w.principal, data, w.rules); err != nil {
		return err
	}
	return schema.ValidateRecordSize(data)
}

func (w *recordWrite) writeRow(ctx context.Context, statement query.Statement) (map[string]any, error) {
	row := w.tx.QueryRow(ctx, statement.SQL, statement.Args...)
	record, err := query.EncodeRecord(w.collection, row)
	return record, query.NormalizeRecordError(err)
}

// Validators see internal IDs for fresh writes and replays alike. Within a
// batch, validation and visibility filtering belong to the outer transaction.
func (w *recordWrite) finish(ctx context.Context, operation BatchOperation, result *MutationResult) error {
	if batched, _ := ctx.Value(batchMutationKey{}).(bool); batched {
		return nil
	}
	request := BatchRequest{Principal: w.principal, RequestID: w.requestID, Operations: []BatchOperation{operation}}
	if err := w.service.validateTransaction(ctx, w.tx, request, []MutationResult{*result}); err != nil {
		return err
	}
	data, err := w.service.publicMutationData(ctx, w.tx, w.catalog, w.collection, *result)
	if err != nil {
		return err
	}
	result.Record.Data = data
	projectMutationResult(w.collection, w.principal, result)
	return nil
}

// A stored receipt may retain public IDs that no longer resolve. Prefer its
// projection over a fresh lookup, then apply current field visibility separately.
func (s *Service) publicMutationData(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, result MutationResult) (map[string]any, error) {
	if result.publicRecord != nil {
		return result.publicRecord, nil
	}
	data := cloneRecordData(result.Record.Data)
	if err := s.projectRecordIdentity(ctx, tx, catalog, collection, data); err != nil {
		return nil, err
	}
	return data, nil
}
