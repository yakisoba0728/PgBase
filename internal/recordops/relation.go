package recordops

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"slices"

	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func prepareRelationWrite(
	catalog schema.Catalog,
	collection schema.Collection,
	mode relation.WriteMode,
	payload map[string]json.RawMessage,
) (*relation.Write, error) {
	write, err := relation.PrepareWrite(catalog, collection, mode, payload)
	if err != nil {
		return nil, normalizeRelationError(err)
	}
	return write, nil
}

func policyCollection(collection schema.Collection) schema.Collection {
	collection.ID = collection.AccessCollectionID()
	return collection
}

// authorizeRelationTargets checks that a user, anonymous or service caller may
// view every relation target the write names. Lock has already reported a
// missing target as relation_target_invalid on its field; a user or anonymous
// caller gets that same error for a target it cannot view, whether its row is
// hidden by the view rule or its whole collection is closed to the caller, so
// a write cannot tell a hidden record from a missing one.
func authorizeRelationTargets(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, principal Principal, write *relation.Write, request *accessrule.RequestContext) error {
	return checkRelationTargets(ctx, tx, catalog, collection, principal, write, request, true)
}

type relationTargetField struct {
	name   string
	target uuid.UUID
	ids    []uuid.UUID
}

// relationTargetFields lists the relation fields a write names, in collection
// field order, with the target IDs each one links.
func relationTargetFields(collection schema.Collection, write *relation.Write) ([]relationTargetField, error) {
	fields := []relationTargetField{}
	for _, field := range collection.Fields {
		if field.Type != schema.TypeRelation || field.Relation == nil {
			continue
		}
		raw, ok := write.Scalar()[field.Name]
		if !ok || string(raw) == "null" {
			continue
		}
		var ids []uuid.UUID
		if field.Relation.Cardinality == schema.RelationSingle {
			var id uuid.UUID
			if json.Unmarshal(raw, &id) != nil {
				return nil, schema.ErrConflict
			}
			ids = []uuid.UUID{id}
		} else if json.Unmarshal(raw, &ids) != nil {
			return nil, schema.ErrConflict
		}
		fields = append(fields, relationTargetField{name: field.Name, target: field.Relation.TargetCollectionID, ids: ids})
	}
	return fields, nil
}

func checkRelationTargets(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, principal Principal, write *relation.Write, request *accessrule.RequestContext, uniformDenial bool) error {
	if principal.Kind == PrincipalAdministrator {
		return nil
	}
	fields, err := relationTargetFields(collection, write)
	if err != nil {
		return err
	}
	byCollection := map[uuid.UUID][]uuid.UUID{}
	order := []uuid.UUID{}
	for _, field := range fields {
		if _, seen := byCollection[field.target]; !seen {
			order = append(order, field.target)
		}
		byCollection[field.target] = append(byCollection[field.target], field.ids...)
	}
	uniformDenial = uniformDenial && (principal.Kind == PrincipalUser || principal.Kind == identity.Anonymous)
	collections := catalogCollectionsByID(catalog)
	for _, collectionID := range order {
		allowed, err := allowsRelationTargets(ctx, tx, catalog, collections, collectionID, principal, byCollection[collectionID], request)
		// A closed target collection still refuses an empty link list as
		// before; only a write that names targets could probe for them.
		if uniformDenial && len(byCollection[collectionID]) != 0 && (errors.Is(err, recordaccess.ErrDenied) || (err == nil && !allowed)) {
			if denied, err := firstUnviewableRelationField(ctx, tx, catalog, collections, principal, fields, "", request); err != nil || denied != "" {
				if err != nil {
					return err
				}
				return relationTargetInvalid(denied)
			}
			return schema.ErrConflict
		}
		if err != nil {
			return err
		}
		if !allowed {
			return query.ErrRecordNotFound
		}
	}
	return nil
}

func allowsRelationTargets(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collections map[uuid.UUID]schema.Collection, collectionID uuid.UUID, principal Principal, ids []uuid.UUID, request *accessrule.RequestContext) (bool, error) {
	target, ok := collections[collectionID]
	if !ok {
		return false, schema.ErrConflict
	}
	seen := map[uuid.UUID]struct{}{}
	unique := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if err := authorizeWriteSubject(ctx, tx, target.AccessCollectionID(), principal, "view"); err != nil {
		return false, err
	}
	if principal.Kind == identity.Service {
		return true, nil
	}
	return allowsWriteRecords(ctx, tx, catalog, policyCollection(target), principal, "view", unique, false, request)
}

// firstUnviewableRelationField names the first field, in collection field
// order and before the field named stop, that links a target the caller cannot
// view. It runs only after a denial or a missing target, so its per-field
// checks cost nothing on the success path.
func firstUnviewableRelationField(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collections map[uuid.UUID]schema.Collection, principal Principal, fields []relationTargetField, stop string, request *accessrule.RequestContext) (string, error) {
	for _, field := range fields {
		if field.name == stop {
			break
		}
		if len(field.ids) == 0 {
			continue
		}
		allowed, err := allowsRelationTargets(ctx, tx, catalog, collections, field.target, principal, field.ids, request)
		if err != nil && !errors.Is(err, recordaccess.ErrDenied) {
			return "", err
		}
		if err != nil || !allowed {
			return field.name, nil
		}
	}
	return "", nil
}

func relationTargetInvalid(field string) error {
	return &relation.ValidationError{Details: []relation.ValidationDetail{{Field: field, Code: "relation_target_invalid"}}}
}

// normalizeRelationLockError is normalizeRelationError for the error of
// relation.Write.Lock. Lock names the first field that links a missing target.
// For a user or anonymous caller an earlier field that links an existing but
// unviewable target is named instead, so the answer is always the first field
// whose target is missing or hidden and never tells the two apart.
func normalizeRelationLockError(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, principal Principal, write *relation.Write, request *accessrule.RequestContext, lockErr error) error {
	lockErr = normalizeRelationError(lockErr)
	var validation *relation.ValidationError
	if (principal.Kind != PrincipalUser && principal.Kind != identity.Anonymous) ||
		!errors.As(lockErr, &validation) || len(validation.Details) != 1 ||
		validation.Details[0].Code != "relation_target_invalid" {
		return lockErr
	}
	fields, err := relationTargetFields(collection, write)
	if err != nil {
		return err
	}
	denied, err := firstUnviewableRelationField(ctx, tx, catalog, catalogCollectionsByID(catalog), principal, fields, validation.Details[0].Field, request)
	if err != nil {
		return err
	}
	if denied != "" {
		return relationTargetInvalid(denied)
	}
	return lockErr
}

// authorizeStoredRelationTargets re-checks every relation the stored record
// holds, including ones the request did not name, so a denial keeps the
// not-found answer of a record the caller cannot fully see.
func authorizeStoredRelationTargets(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, principal Principal, record map[string]any, request *accessrule.RequestContext) error {
	payload := map[string]json.RawMessage{}
	for _, field := range collection.Fields {
		if field.Type != schema.TypeRelation {
			continue
		}
		raw, err := json.Marshal(record[field.Name])
		if err != nil {
			return schema.ErrConflict
		}
		payload[field.Name] = raw
	}
	write, err := prepareRelationWrite(catalog, collection, relation.PatchWrite, payload)
	if err != nil {
		return err
	}
	return checkRelationTargets(ctx, tx, catalog, collection, principal, write, request, false)
}

func bindRecordRelations(catalog schema.Catalog, collection schema.Collection) (*relation.Bindings, error) {
	if !slices.ContainsFunc(collection.Fields, func(field schema.Field) bool { return field.Type == schema.TypeRelation }) {
		return nil, nil
	}
	bindings, err := relation.Bind(catalog, collection)
	if err != nil {
		return nil, schema.ErrConflict
	}
	return bindings, nil
}

func normalizeRelationError(err error) error {
	if err == nil {
		return nil
	}
	var validation *relation.ValidationError
	if errors.As(err, &validation) {
		return validation
	}
	if errors.Is(err, relation.ErrSourceNotFound) {
		return query.ErrRecordNotFound
	}
	if errors.Is(err, relation.ErrInvalidBinding) || errors.Is(err, relation.ErrInvalidStoredValue) {
		return schema.ErrConflict
	}
	return err
}
