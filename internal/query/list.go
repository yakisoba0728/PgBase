package query

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type listResult struct {
	page        RecordPage
	expanded    []ExpandedRecord
	querySteps  int
	byteLimited bool
	plan        rootPlan
	traversal   membership.Traversal
	wirePage    *wirePage
	// ordered is false for a random sort, whose page never carries a cursor.
	ordered bool
}

// exactTotal is the total the page itself proves in the same snapshot: a first
// read (no cursor) of an ordered result that needs no next cursor holds every
// match from its offset on. An empty page past offset 0 proves nothing.
func (r listResult) exactTotal(request ListRequest) (int64, bool) {
	if !r.ordered || request.Cursor != "" || r.page.NextCursor != "" || request.Offset > 0 && len(r.page.Items) == 0 {
		return 0, false
	}
	return int64(request.Offset + len(r.page.Items)), true
}

func (s *Service) readList(ctx context.Context, request ListRequest, readCatalog catalogReader) (result listResult, err error) {
	started := time.Now()
	relationOperation := requestTextAddressesRelation(request.Expand, request.Filter, request.Sort)
	defer s.finishReadOperation(
		ctx, readTelemetryOperation(request.Expand), started, &err, &relationOperation,
	)
	filterNode, requestedSort, err := s.parseListRequest(request)
	if err != nil {
		return listResult{}, err
	}
	err = readCatalog(ctx, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		var operation bool
		var readErr error
		result, operation, readErr = s.readListInTx(ctx, tx, catalog, collection, request, filterNode, requestedSort)
		relationOperation = relationOperation || operation
		if readErr != nil {
			return readErr
		}
		if err := result.finalizeWire(request.projectWire); err != nil || !request.Total {
			return err
		}
		total, exact := result.exactTotal(request)
		var countErr error
		if !exact {
			total, countErr = countPageMatches(ctx, tx, collection, result, maximumListTotal+1)
		}
		result.page.TotalCapped = total > maximumListTotal
		total = min(total, maximumListTotal)
		result.page.TotalItems = &total
		return countErr
	}, request.Collection)
	return result, err
}

func (s *Service) readNativeListInTx(
	ctx context.Context,
	tx pgx.Tx,
	catalog schema.Catalog,
	collection schema.Collection,
	request ListRequest,
	filterNode filterNode,
	requestedSort []SortKey,
) (listResult, bool, error) {
	relationOperation := requestAddressesRelationField(collection, filterNode, effectiveSortKeys(requestedSort))
	rootPlan, err := s.planNativeRead(ctx, tx, catalog, collection, request, filterNode, requestedSort)
	if err != nil {
		return listResult{}, relationOperation, err
	}
	projection, err := compileRecordProjection(collection, request.Principal, request.Fields)
	if err != nil {
		return listResult{}, false, err
	}
	var expansion expandPlan
	var usage *expansionUsage
	if request.Expand != "" {
		usage = &expansionUsage{limits: s.expandLimits, pageResult: true}
		expansion, err = s.planExpansion(catalog, collection, request.Principal, request.Expand)
		if err != nil {
			return listResult{}, false, err
		}
	}
	if request.Principal.Kind == identity.User || request.Principal.Kind == identity.Anonymous {
		rootPlan.outputRuleScope, err = bindOutputRuleScope(ctx, tx, catalog, collection, expansion)
		if err != nil {
			return listResult{}, false, err
		}
	}
	traversal, err := s.resolveReadTraversal(ctx, tx, collection)
	if err != nil {
		return listResult{}, relationOperation, err
	}
	rootRequest := rootPageReadRequest{
		plan: rootPlan, cursorToken: request.Cursor, limit: request.Limit,
		operationTime: traversal.TransactionTime, traversal: traversal, offset: request.Offset,
		project: request.projectRoot,
	}
	rootRequest.configureHydration(ctx, tx, catalog, collection, request, projection, usage)
	root, err := s.readRootPageInTx(ctx, tx, rootRequest)
	if err != nil {
		return listResult{}, relationOperation, err
	}
	result := listResult{
		page: root.page, byteLimited: root.byteLimited, ordered: !rootPlan.order().random(),
		plan: root.plan, traversal: traversal,
	}
	assembler := pageAssembler{
		cursors: s.cursors, order: root.order, expiresAt: root.expiresAt, maximumBytes: maximumRecordPageBytes,
		cursorV5: root.cursorV5,
	}
	anchors := root.candidates
	if usage != nil {
		expanded, err := s.executeMaterializedExpandPlan(ctx, tx, catalog, collection, root.page.Items, expansion, request.Principal, request.RuleContext, usage)
		if err != nil {
			return listResult{}, relationOperation, err
		}
		assembler.maximumBytes = s.expandLimits.maxBytes
		anchors, err = result.applyExpansion(expanded, anchors, assembler, projection)
		if err != nil {
			return listResult{}, relationOperation, err
		}
		result.querySteps = usage.querySteps
	} else if rootRequest.project == nil {
		for _, item := range result.page.Items {
			hideRecordFields(collection, request.Principal, item)
		}
	}
	if request.projectWire != nil {
		result.wirePage = &wirePage{anchors: anchors, assembler: assembler}
	}
	return result, relationOperation, nil
}

// Expansion can change the byte boundary after the root page is assembled.
// Keep each retained cursor anchor aligned with its projected response item.
func (r *listResult) applyExpansion(expanded []ExpandedRecord, roots []pageCandidate, assembler pageAssembler, projection recordProjection) ([]pageCandidate, error) {
	candidates := make([]pageCandidate, len(expanded))
	for i := range expanded {
		candidates[i] = pageCandidate{
			id: roots[i].id, root: roots[i].root, wire: expanded[i],
			cursorValues: roots[i].cursorValues, oversized: expanded[i].oversized,
		}
	}
	keep, cursor, err := assembler.finish(candidates, r.page.NextCursor != "")
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, keep)
	for i := range keep {
		items[i], err = expanded[i].Flatten()
		if err != nil {
			return nil, err
		}
	}
	r.page = projection.applyPage(RecordPage{Items: items, NextCursor: cursor})
	r.expanded = expanded[:keep]
	r.byteLimited = r.byteLimited || keep < len(expanded)
	return candidates[:keep], nil
}

// Plain pages can stream or defer relation work. Expanded pages charge
// hydration to the expansion budget before fetching any related records.
func (r *rootPageReadRequest) configureHydration(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, request ListRequest, projection recordProjection, usage *expansionUsage) {
	if usage == nil {
		if r.project == nil && !projection.Empty() {
			r.project = func(item map[string]any) map[string]any {
				hideRecordFields(collection, request.Principal, item)
				return projection.apply(item)
			}
		}
		if multipleRelationFieldCount(collection) != 0 || r.project != nil && collectionHasRelation(collection) {
			r.hydrator = newRootHydrator(tx, catalog, collection, request.Principal)
			r.hydrator.ruleContext = request.RuleContext
			r.hydrator.project = r.project
		} else if collectionHasRelation(collection) {
			r.hydrate = func(items []map[string]any) error {
				return filterRelationValues(ctx, tx, catalog, collection, items, request.Principal, request.RuleContext)
			}
		}
	} else {
		r.charge = usage.takeQuerySteps
		r.hydrate = func(items []map[string]any) error {
			if len(items) == 0 {
				return nil
			}
			if err := usage.takeQuerySteps(multipleRelationFieldCount(collection)); err != nil {
				return err
			}
			return hydrateRelationRecordsBounded(ctx, tx, catalog, collection, items, request.Principal, request.RuleContext, usage)
		}
	}
}

func (s *Service) planNativeRead(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, collection schema.Collection, request ListRequest, filterNode filterNode, requestedSort []SortKey) (rootPlan, error) {
	if err := rejectHiddenQueryFields(catalog, collection, request.Principal, filterNode, requestedSort); err != nil {
		return rootPlan{}, err
	}
	if err := authorizePrincipal(ctx, tx, collection, request.Principal, "list"); err != nil {
		return rootPlan{}, err
	}
	if err := validateSQLViewIdentity(ctx, tx, collection); err != nil {
		return rootPlan{}, err
	}
	relationPlan, err := compileRelationListPlan(catalog, collection, filterNode, effectiveSortKeys(requestedSort))
	if err != nil {
		if request.Cursor != "" && validationField(err, "sort") {
			return rootPlan{}, invalidCursor()
		}
		return rootPlan{}, err
	}
	if err := rejectHiddenRelationPlan(request.Principal, relationPlan); err != nil {
		return rootPlan{}, err
	}
	if err := bindRelationKeyVisibility(ctx, tx, &relationPlan, request.Principal); err != nil {
		return rootPlan{}, err
	}
	if relationListPlanUsesRelation(relationPlan) {
		if err := bindRelationPolicies(ctx, tx, &relationPlan, request.Principal); err != nil {
			return rootPlan{}, err
		}
	}
	plan := plannedRootPlan(filterNode, relationPlan)
	plan.catalogVersion, plan.principal = catalog.Version, request.Principal
	plan.ruleContext = request.RuleContext
	plan.policyCollection, err = sourcePolicyCollection(catalog, collection)
	if err != nil {
		return rootPlan{}, err
	}
	if request.Principal.Kind == identity.User || request.Principal.Kind == identity.Anonymous {
		rules, revision, err := loadReadRules(ctx, tx, collection.AccessCollectionID())
		if err != nil {
			return rootPlan{}, err
		}
		if revision == 0 && request.Principal.Kind == identity.User {
			ownerID := request.Principal.ID
			plan.ownerID = &ownerID
		} else {
			plan.rule = &rules.List
			plan.ruleRevision = revision
		}
	}
	return plan, nil
}

// Count with the same bound filter and traversal as the list. Sort-only
// joins are unnecessary and can repeat root records.
func countPageMatches(ctx context.Context, tx pgx.Tx, collection schema.Collection, result listResult, limit int) (int64, error) {
	plan := result.plan
	plan.relation.order.terms = nil
	return countMatchingRows(ctx, tx, collection, plan, result.traversal, limit)
}

func (s *Service) countPlanInTx(ctx context.Context, tx pgx.Tx, collection schema.Collection, plan rootPlan, limit int) (int64, error) {
	traversal, err := s.resolveReadTraversal(ctx, tx, collection)
	if err != nil {
		return 0, err
	}
	return countMatchingRows(ctx, tx, collection, plan, traversal, limit)
}

func countMatchingRows(ctx context.Context, tx pgx.Tx, collection schema.Collection, plan rootPlan, traversal membership.Traversal, limit int) (int64, error) {
	var highWater *int64
	if !collection.IsSQLView() {
		highWater = &traversal.HighWater
	}
	plan.countLimit = limit
	statement, err := plan.countStatement(highWater)
	if err != nil {
		return 0, err
	}
	var total int64
	err = tx.QueryRow(ctx, statement.SQL, statement.Args...).Scan(&total)
	return total, functionFilterQueryError(plan.relation.filter, err)
}
