package query

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type getResult struct {
	record   Record
	expanded ExpandedRecord
}

func (s *Service) Get(ctx context.Context, request GetRequest) (Record, error) {
	result, err := s.readGet(ctx, request, s.inTxCatalog)
	return result.record, err
}

// GetPinned uses a catalog which the caller already pinned on this transaction.
func (s *Service) GetPinned(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, request GetRequest) (Record, error) {
	result, err := s.readGet(ctx, request, pinnedCatalogReader(tx, catalog))
	return result.record, err
}

func (s *Service) readGet(ctx context.Context, request GetRequest, readCatalog catalogReader) (getResult, error) {
	if err := s.ready(); err != nil {
		return getResult{}, err
	}
	if !request.Principal.Valid() {
		return getResult{}, validation("principal", "invalid")
	}
	if request.ID == uuid.Nil {
		return getResult{}, validation("id", "invalid")
	}
	var result getResult
	err := readCatalog(ctx, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		return s.readGetInTx(ctx, tx, catalog, collection, request, &result)
	}, request.Collection)
	if err != nil {
		return getResult{}, err
	}
	return result, nil
}

func (s *Service) readNativeGetInTx(
	ctx context.Context,
	tx pgx.Tx,
	catalog schema.Catalog,
	collection schema.Collection,
	request GetRequest,
	result *getResult,
) error {
	if err := authorizePrincipal(ctx, tx, collection, request.Principal, "view"); err != nil {
		return err
	}
	projection, err := compileRecordProjection(collection, request.Principal, request.Fields)
	if err != nil {
		return err
	}
	if err := validateSQLViewIdentity(ctx, tx, collection); err != nil {
		return err
	}
	statement := compileSelectByIDWithRevision(collection, request.ID)
	if request.Principal.Kind == identity.User || request.Principal.Kind == identity.Anonymous {
		rules, _, err := loadReadRules(ctx, tx, collection.AccessCollectionID())
		if err != nil {
			return err
		}
		policyTarget, err := sourcePolicyCollection(catalog, collection)
		if err != nil {
			return err
		}
		predicate, args, err := compilePolicyPredicateWithRequest(rules.View, collection, policyTarget, collection.TableName, request.Principal, len(statement.Args), catalog, request.RuleContext)
		if err != nil {
			return err
		}
		statement.SQL += " AND (" + predicate + ")"
		statement.Args = append(statement.Args, args...)
	}
	revisionRow := &revisionTrailingScanner{row: tx.QueryRow(ctx, statement.SQL, statement.Args...)}
	root, err := EncodeRecord(collection, revisionRow)
	if err := recordQueryError(err); err != nil {
		return err
	}

	usage := &expansionUsage{limits: s.expandLimits}
	var plan expandPlan
	if request.Expand != "" {
		plan, err = s.planExpansion(catalog, collection, request.Principal, request.Expand)
		if err != nil {
			return err
		}
	}
	if err := usage.takeQuerySteps(1 + multipleRelationFieldCount(collection)); err != nil {
		return err
	}
	roots := []map[string]any{root}
	if err := hydrateRelationRecordsBounded(ctx, tx, catalog, collection, roots, request.Principal, request.RuleContext, usage); err != nil {
		return err
	}
	var response map[string]any
	if request.Expand == "" {
		if err := validateExpandedRecordSize(ExpandedRecord{Root: root}, usage.limits.maxBytes); err != nil {
			return err
		}
		response = cloneRecord(root)
		hideRecordFields(collection, request.Principal, response)
	} else {
		expanded, err := s.executeMaterializedExpandPlan(ctx, tx, catalog, collection, roots, plan, request.Principal, request.RuleContext, usage)
		if err != nil {
			return err
		}
		result.expanded = expanded[0]
		result.expanded.querySteps = usage.querySteps
		if err := validateExpandedRecordSize(result.expanded, s.expandLimits.maxBytes); err != nil {
			return err
		}
		response, err = result.expanded.Flatten()
		if err != nil {
			return err
		}
	}

	// collection is catalog.Collections[request.Collection], so the digest
	// shared on this immutable catalog is the one SchemaDigest would compute.
	digest, err := derivedCatalog(catalog).schemaDigest(collection)
	if err != nil {
		return err
	}
	// The revision was read beside the record row; validating it here keeps
	// the former ReadRevision error position.
	version, validator, present, err := recordartifact.RevisionFromColumns(revisionRow.version, revisionRow.validator)
	if err != nil {
		return err
	}
	etag, err := recordartifact.ETag(collection.ID, request.ID, digest, root, validator, present)
	if err != nil {
		return err
	}
	result.record = Record{Data: projection.apply(response), ETag: etag, Version: version}
	return nil
}
