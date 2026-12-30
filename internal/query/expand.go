package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/relation"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type expansionUsage struct {
	limits                              expandLimits
	rows, querySteps, materializedBytes int
	pageResult                          bool
}

func (u *expansionUsage) takeMaterializedRecord(record map[string]any) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	count := len(encoded)
	if count < 0 || count > u.limits.maxBytes || u.materializedBytes > u.limits.maxBytes-count {
		return validation("response", "response_too_large")
	}
	u.materializedBytes += count
	return nil
}

func (u *expansionUsage) takeRows(count int) error {
	if count < 0 || u.rows > u.limits.maxRows-count {
		return expandBudgetError()
	}
	u.rows += count
	return nil
}

func (u *expansionUsage) takeQuerySteps(count int) error {
	if count < 0 || u.querySteps > u.limits.maxQuerySteps-count {
		return expandBudgetError()
	}
	u.querySteps += count
	return nil
}

func (s *Service) planExpansion(catalog schema.Catalog, collection schema.Collection, principal Principal, text string) (expandPlan, error) {
	plan, err := compileExpandPlan(catalog, collection, text, s.expandLimits)
	if err != nil {
		return expandPlan{}, err
	}
	if err := rejectHiddenExpand(principal, plan.nodes); err != nil {
		return expandPlan{}, err
	}
	return plan, nil
}

func collectionHasRelation(collection schema.Collection) bool {
	for _, field := range collection.Fields {
		if field.Type == schema.TypeRelation {
			return true
		}
	}
	return false
}

func authorizePrincipal(ctx context.Context, tx pgx.Tx, collection schema.Collection, principal Principal, action string) error {
	if principal.Kind == identity.Administrator {
		return nil
	}
	return authorizeReadSubject(ctx, tx, collection.AccessCollectionID(), principal, action)
}

func validateExpandedRecordSize(record ExpandedRecord, maximumBytes int) error {
	if record.oversized {
		return validation("response", "response_too_large")
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("measure expanded record response: %w", err)
	}
	if len(encoded)+1 > maximumBytes {
		return validation("response", "response_too_large")
	}
	return nil
}

type relationReferences struct {
	present bool
	ids     []uuid.UUID
}

func relationIDs(field schema.Field, record map[string]any) (relationReferences, error) {
	value, present := record[field.Name]
	if !present {
		// Treating a missing relation as null would hide catalog/storage drift.
		return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	if field.Relation == nil {
		return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	if field.Relation.Cardinality == schema.RelationSingle {
		if value == nil {
			return relationReferences{present: true}, nil
		}
		text, ok := value.(string)
		if !ok {
			return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
		}
		id, err := uuid.Parse(text)
		if err != nil || id == uuid.Nil || id.String() != text {
			return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
		}
		return relationReferences{present: true, ids: []uuid.UUID{id}}, nil
	}
	if field.Relation.Cardinality != schema.RelationMultiple {
		return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	var values []string
	switch typed := value.(type) {
	case []string:
		values = typed
	case []any:
		values = make([]string, len(typed))
		for index, member := range typed {
			text, ok := member.(string)
			if !ok {
				return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
			}
			values[index] = text
		}
	default:
		return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
	}
	ids := make([]uuid.UUID, len(values))
	seen := make(map[uuid.UUID]struct{}, len(values))
	for index, text := range values {
		id, err := uuid.Parse(text)
		if err != nil || id == uuid.Nil || id.String() != text {
			return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
		}
		if _, duplicate := seen[id]; duplicate {
			return relationReferences{}, relationHydrationFailure(relation.ErrInvalidStoredValue)
		}
		seen[id] = struct{}{}
		ids[index] = id
	}
	return relationReferences{present: true, ids: ids}, nil
}

func (s *Service) fetchExpansionTargets(
	ctx context.Context,
	tx pgx.Tx,
	catalog schema.Catalog,
	collection schema.Collection,
	ids []uuid.UUID,
	principal Principal,
	ruleContext *accessrule.RequestContext,
	usage *expansionUsage,
) (map[uuid.UUID]map[string]any, error) {
	targets := make(map[uuid.UUID]map[string]any, len(ids))
	if len(ids) == 0 {
		return targets, nil
	}
	if err := authorizeReadSubject(ctx, tx, collection.AccessCollectionID(), principal, "view"); err != nil {
		return nil, err
	}
	selectedMultiFields := multipleRelationFieldNames(collection)
	hydrationSteps := len(selectedMultiFields)
	requiredSteps := 1 + hydrationSteps
	if err := usage.takeQuerySteps(requiredSteps); err != nil {
		return nil, err
	}
	statement := compileExpandTargetSelect(collection, ids)
	if principal.Kind == identity.User || principal.Kind == identity.Anonymous {
		rules, _, err := loadReadRules(ctx, tx, collection.AccessCollectionID())
		if err != nil {
			return nil, err
		}
		policyTarget, err := sourcePolicyCollection(catalog, collection)
		if err != nil {
			return nil, err
		}
		predicate, args, err := compilePolicyPredicateWithRequest(rules.View, collection, policyTarget, collection.TableName, principal, len(statement.Args), catalog, ruleContext)
		if err != nil {
			return nil, err
		}
		statement.SQL = injectBeforeOrder(statement.SQL, " AND ("+predicate+")")
		statement.Args = append(statement.Args, args...)
	}
	rows, err := tx.Query(ctx, statement.SQL, statement.Args...)
	if err != nil {
		return nil, expansionTargetFailure(err)
	}
	records := make([]map[string]any, 0, len(ids))
	for rows.Next() {
		record, err := EncodeRecord(collection, rows)
		if err != nil {
			rows.Close()
			return nil, expansionTargetFailure(err)
		}
		if err := usage.takeMaterializedRecord(record); err != nil {
			rows.Close()
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, expansionTargetFailure(err)
	}
	rows.Close()
	if hydrationSteps != 0 {
		bindings, err := relation.Bind(catalog, collection)
		if err != nil {
			return nil, relationHydrationFailure(err)
		}
		sourceIDs, recordsByID, err := indexRelationRecords(records)
		if err != nil {
			return nil, err
		}
		remaining := usage.limits.maxRows - usage.rows
		if remaining < 0 {
			return nil, expandBudgetError()
		}
		used, err := bindings.HydrateFieldsBounded(ctx, tx, sourceIDs, recordsByID, selectedMultiFields, remaining)
		if errors.Is(err, relation.ErrHydrationBudgetExceeded) {
			return nil, expandBudgetError()
		}
		if err != nil {
			return nil, relationHydrationFailure(err)
		}
		if err := usage.takeRows(used); err != nil {
			return nil, err
		}
	}
	if err := filterRelationValues(ctx, tx, catalog, collection, records, principal, ruleContext); err != nil {
		return nil, err
	}
	for _, record := range records {
		id, err := canonicalRecordID(record)
		if err != nil {
			return nil, err
		}
		if _, duplicate := targets[id]; duplicate {
			return nil, errors.New("read expanded targets: duplicate record id")
		}
		targets[id] = record
	}
	return targets, nil
}

func expansionTargetFailure(err error) error {
	if isCatalogDriftFailure(err) {
		return schema.ErrConflict
	}
	return fmt.Errorf("read expanded targets: %w", err)
}

func isCatalogDriftFailure(err error) bool {
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		switch postgresError.Code {
		case "42P01", // undefined_table
			"42703", // undefined_column
			"42804": // datatype_mismatch
			return true
		}
	}
	var scanError *RecordScanError
	return errors.As(err, &scanError)
}

func compileExpandTargetSelect(collection schema.Collection, ids []uuid.UUID) Statement {
	return Statement{
		SQL: "SELECT " + selectedColumns(collection) + " FROM " + quotedTable(collection) +
			" WHERE " + quoted("id") + " = any($1::uuid[]) ORDER BY " + quoted("id"),
		Args: []any{ids},
	}
}

func multipleRelationFieldNames(collection schema.Collection) []string {
	names := make([]string, 0)
	for _, field := range fieldsByOrdinal(collection) {
		if isMultipleRelation(field) {
			names = append(names, field.Name)
		}
	}
	return names
}

func multipleRelationFieldCount(collection schema.Collection) int {
	return len(multipleRelationFieldNames(collection))
}

func uniqueSortedIDs(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	result := make([]uuid.UUID, 0, len(seen))
	for id := range seen {
		result = append(result, id)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].String() < result[right].String() })
	return result
}

func canonicalRecordID(record map[string]any) (uuid.UUID, error) {
	text, ok := record[systemFieldID].(string)
	if !ok {
		return uuid.Nil, errors.New("read expanded targets: invalid record id")
	}
	id, err := uuid.Parse(text)
	if err != nil || id == uuid.Nil || id.String() != text {
		return uuid.Nil, errors.New("read expanded targets: invalid record id")
	}
	return id, nil
}

func cloneRecord(record map[string]any) map[string]any {
	if record == nil {
		return nil
	}
	cloned := make(map[string]any, len(record))
	for name, value := range record {
		cloned[name] = cloneJSONValue(value)
	}
	return cloned
}

func cloneJSONValue(value any) any {
	switch typed := value.(type) {
	case json.RawMessage:
		return append(json.RawMessage(nil), typed...)
	case []string:
		return append([]string(nil), typed...)
	case []any:
		cloned := make([]any, len(typed))
		for index := range typed {
			cloned[index] = cloneJSONValue(typed[index])
		}
		return cloned
	case []map[string]any:
		cloned := make([]map[string]any, len(typed))
		for index := range typed {
			cloned[index] = cloneRecord(typed[index])
		}
		return cloned
	case map[string]any:
		return cloneRecord(typed)
	default:
		return typed
	}
}
