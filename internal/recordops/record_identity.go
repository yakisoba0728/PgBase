package recordops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (s *Service) resolveRecordID(ctx context.Context, collectionName string, internal uuid.UUID, public string) (uuid.UUID, error) {
	var db recordidentity.DB = s.pool
	var catalog schema.Catalog
	var err error
	if tx, borrowed, txErr := s.pool.BorrowedTransaction(ctx); borrowed {
		if txErr != nil {
			return uuid.Nil, txErr
		}
		db = tx
		catalog, err = s.schemas.EnsureCurrent(ctx, tx)
	} else {
		catalog, err = s.schemas.Catalog(ctx)
	}
	if err != nil {
		return uuid.Nil, err
	}
	return s.resolveRecordIDInCatalog(ctx, db, catalog, collectionName, internal, public)
}

// resolveRecordIDInCatalog resolves against a catalog the caller already pinned
// in db's transaction, so an owned update or delete needs no catalog transaction.
func (s *Service) resolveRecordIDInCatalog(ctx context.Context, db recordidentity.DB, catalog schema.Catalog, collectionName string, internal uuid.UUID, public string) (uuid.UUID, error) {
	collection, ok := catalog.Collections[collectionName]
	if !ok {
		return uuid.Nil, query.ErrCollectionNotFound
	}
	if public != "" {
		id, err := s.identities.Resolve(ctx, db, collection, public)
		return id, normalizeIdentityMutationError(err)
	}
	if collection.RecordID.Kind == schema.RecordIDText || internal == uuid.Nil {
		return uuid.Nil, &Error{Code: CodeInvalidRecordID}
	}
	return internal, nil
}

// Borrowed updates and deletes resolve the target before preparation. Owned
// transactions defer it until the schema is pinned, avoiding an extra catalog
// transaction while resolving the original request on every retry.
type mutationTarget struct {
	collection string
	internal   uuid.UUID
	public     string
	deferred   bool
}

func (s *Service) prepareMutationTarget(ctx context.Context, collection string, internal uuid.UUID, public string) (mutationTarget, error) {
	_, borrowed, err := s.pool.BorrowedTransaction(ctx)
	if err != nil {
		return mutationTarget{}, err
	}
	if borrowed {
		internal, err = s.resolveRecordID(ctx, collection, internal, public)
		if err != nil {
			return mutationTarget{}, err
		}
	}
	return mutationTarget{collection: collection, internal: internal, public: public, deferred: !borrowed}, nil
}

func (s *Service) resolveMutationTarget(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, target mutationTarget) (uuid.UUID, error) {
	if !target.deferred {
		return target.internal, nil
	}
	return s.resolveRecordIDInCatalog(ctx, tx, catalog, target.collection, target.internal, target.public)
}

// Record identity errors still outrank later preparation failures even when
// normal ID resolution was deferred to the main transaction.
func (s *Service) recordIDErrorFirst(ctx context.Context, target mutationTarget, err error) error {
	if target.deferred {
		if _, resolveErr := s.resolveRecordID(ctx, target.collection, target.internal, target.public); resolveErr != nil {
			return resolveErr
		}
	}
	return err
}

func recordIdentityInput(collection schema.Collection, input map[string]json.RawMessage, preset uuid.UUID) (map[string]json.RawMessage, uuid.UUID, *string, error) {
	clean := cloneRawInput(input)
	raw, present := clean["id"]
	delete(clean, "id")
	if !present {
		return clean, preset, nil, nil
	}
	var public string
	if json.Unmarshal(raw, &public) != nil || public == "" {
		return nil, uuid.Nil, nil, &Error{Code: CodeInvalidRecordID}
	}
	if collection.RecordID.Kind == schema.RecordIDText {
		return clean, preset, &public, nil
	}
	id, err := uuid.Parse(public)
	if err != nil || id == uuid.Nil || preset != uuid.Nil && preset != id {
		return nil, uuid.Nil, nil, &Error{Code: CodeInvalidRecordID}
	}
	return clean, id, &public, nil
}

func (s *Service) projectRecordIdentity(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, data map[string]any) error {
	if err := s.identities.Project(ctx, tx, catalog, collection, data); err != nil {
		return normalizeIdentityMutationError(err)
	}
	return nil
}

func normalizeIdentityMutationError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, recordidentity.ErrInvalid) {
		return &Error{Code: CodeInvalidRecordID}
	}
	if errors.Is(err, recordidentity.ErrConflict) {
		return &Error{Code: CodeRecordIDConflict}
	}
	if errors.Is(err, recordidentity.ErrNotFound) {
		return query.ErrRecordNotFound
	}
	return err
}

func cloneRecordData(source map[string]any) map[string]any {
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

// resolveRelationIdentities replaces the public relation target IDs of input
// with internal ones. An administrator or service caller that names a text ID
// no record holds gets not-found, as before. A user or anonymous caller does
// not: the ID becomes an internal ID no record has, so relation.Write.Lock
// answers it with relation_target_invalid on its field exactly as it answers a
// missing UUID target, and the field-order rule of normalizeRelationLockError
// applies to it. A hidden text target already reaches that same answer through
// authorizeRelationTargets, so a write cannot tell a hidden text ID from a
// missing one either. The same text ID maps to the same stand-in within one
// request, so a repeated missing ID is a duplicate exactly like a repeated
// hidden one.
func (s *Service) resolveRelationIdentities(ctx context.Context, tx recordidentity.DB, catalog schema.Catalog, collection schema.Collection, principal Principal, input map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	result := cloneRawInput(input)
	uniformMissing := principal.Kind == PrincipalUser || principal.Kind == identity.Anonymous
	type missingTarget struct {
		collection uuid.UUID
		public     string
	}
	standIns := map[missingTarget]uuid.UUID{}
	for _, field := range collection.Fields {
		if field.Relation == nil {
			continue
		}
		raw, present := result[field.Name]
		if !present || string(raw) == "null" {
			continue
		}
		target, ok := catalog.CollectionByID(field.Relation.TargetCollectionID)
		if !ok {
			return nil, schema.ErrConflict
		}
		var public []string
		if field.Relation.Cardinality == schema.RelationSingle {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return nil, &Error{Code: CodeInvalidRecordID}
			}
			public = []string{value}
		} else if json.Unmarshal(raw, &public) != nil || public == nil {
			return nil, &Error{Code: CodeInvalidRecordID}
		}
		var ids []uuid.UUID
		var err error
		if uniformMissing {
			ids, err = s.identities.LookupMany(ctx, tx, target, public)
		} else {
			ids, err = s.identities.ResolveMany(ctx, tx, target, public)
		}
		if err != nil {
			return nil, normalizeIdentityMutationError(err)
		}
		for i := range ids {
			if ids[i] != uuid.Nil {
				continue
			}
			key := missingTarget{collection: target.ID, public: public[i]}
			standIn, ok := standIns[key]
			if !ok {
				standIn = uuid.New()
				standIns[key] = standIn
			}
			ids[i] = standIn
		}
		var encoded []byte
		if field.Relation.Cardinality == schema.RelationSingle {
			encoded, err = json.Marshal(ids[0].String())
		} else {
			values := make([]string, len(ids))
			for i := range ids {
				values[i] = ids[i].String()
			}
			encoded, err = json.Marshal(values)
		}
		if err != nil {
			return nil, err
		}
		result[field.Name] = encoded
	}
	return result, nil
}
