package realtime

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type eventQueryPlan struct {
	collection       schema.Collection
	recordID         uuid.UUID
	publicID         string
	predicate        string
	args             []any
	alwaysJoinRecord bool
}

func (r *replaySnapshot) prepareEventQuery(ctx context.Context, request ReadRequest, collection schema.Collection) (eventQueryPlan, error) {
	catalog := r.catalog
	rules, revision, err := r.loadRules(ctx, collection.ID)
	if err != nil {
		return eventQueryPlan{}, err
	}
	if request.PublicID != "" {
		request.RecordID, err = r.resolve(ctx, collection, request.PublicID)
		if err != nil {
			return eventQueryPlan{}, err
		}
	}
	if err := validateEventFields(collection, request.Principal, request.Fields); err != nil {
		return eventQueryPlan{}, err
	}
	predicate, args, err := eventAccessPredicate(catalog, collection, request, rules, revision)
	if err != nil {
		return eventQueryPlan{}, err
	}
	if request.Filter != "" {
		if err := query.ValidateFilterFields(catalog, collection, request.Principal, request.Filter); err != nil {
			return eventQueryPlan{}, err
		}
		filterSQL, filterArgs, compileErr := query.CompileRecordPredicate(collection, request.Filter, aclRecordAlias, 2+len(args))
		if compileErr != nil {
			if relationFilterUnsupported(compileErr) {
				return eventQueryPlan{}, ErrRelationFilterRequiresCurrentRecord
			}
			return eventQueryPlan{}, compileErr
		}
		predicate = "(" + predicate + ") AND (" + filterSQL + ")"
		args = append(args, filterArgs...)
	}
	return eventQueryPlan{
		collection: collection, recordID: request.RecordID, publicID: request.PublicID,
		predicate: predicate, args: args, alwaysJoinRecord: r.alwaysJoinRecord,
	}, nil
}

func eventAccessPredicate(catalog schema.Catalog, collection schema.Collection, request ReadRequest, rules accessrule.Rules, revision int64) (string, []any, error) {
	var err error
	predicate, args := "false", []any{}
	if request.Principal.Kind == identity.Administrator {
		predicate = "true"
	} else if revision == 0 && request.Principal.Kind == identity.User {
		predicate, args = "event.owner_user_id=$3", []any{request.Principal.ID}
	} else if revision != 0 {
		rule := accessrule.Rule{Op: "all", Args: []accessrule.Rule{rules.List, rules.View}}
		policy := accessrule.PolicyContext{
			Catalog: catalog, Collection: collection, Alias: aclRecordAlias, Principal: request.Principal,
			Request: request.RuleContext, ArgOffset: 2, EventAlias: "event",
		}
		predicate, args, err = accessrule.CompilePolicy(rule, policy)
		if err != nil {
			return "", nil, err
		}
		// The payload is the event-time snapshot, so a record rule must hold
		// for that snapshot as well as for the current row. Otherwise a
		// version that failed the rule when it was written (a draft, or a row
		// owned by someone else) would be replayed once the row passes today.
		if referencesACLRecord(predicate) {
			policy.Alias, policy.ArgOffset = aclSnapshotAlias, 2+len(args)
			snapshotPredicate, snapshotArgs, err := accessrule.CompilePolicy(rule, policy)
			if err != nil {
				return "", nil, err
			}
			predicate = "(" + snapshotPredicate + ") AND (" + predicate + ")"
			args = append(args, snapshotArgs...)
		}
	}
	return predicate, args, nil
}

// The first two placeholders are reserved for collection and cursor.
func (plan eventQueryPlan) statement(cursor int64) (string, []any) {
	statement := `SELECT event.sequence,event.event_id,event.collection_name,event.record_id,event.operation,event.record_version,outbox.record_snapshot,outbox.envelope->'publicRecord',outbox.envelope->'relations'
 FROM pgbase_meta.realtime_events event JOIN pgbase_meta.record_outbox outbox ON outbox.event_id=event.event_id`
	statement += plan.recordJoins()
	statement += `
 WHERE event.collection_id=$1 AND event.sequence>$2`
	args := append([]any{plan.collection.ID, cursor}, plan.args...)
	if plan.publicID != "" {
		offset := len(args) + 1
		statement += ` AND (outbox.envelope->'publicRecord'->>'id'=$` + fmt.Sprint(offset) + ` OR (NOT (outbox.envelope ? 'publicRecord') AND event.record_id=$` + fmt.Sprint(offset+1) + `))`
		args = append(args, plan.publicID, plan.recordID)
	} else if plan.recordID != uuid.Nil {
		statement += ` AND event.record_id=$` + fmt.Sprint(len(args)+1)
		args = append(args, plan.recordID)
	}
	statement += ` AND (` + plan.predicate + `) ORDER BY event.sequence LIMIT ` + strconv.Itoa(batchSize)
	return statement, args
}

// Construct the typed snapshot only when a compiled predicate reads it.
// Public and owner-only rules can replay directly from the envelope.
func (plan eventQueryPlan) recordJoins() string {
	current := plan.alwaysJoinRecord || referencesACLRecord(plan.predicate)
	historical := plan.alwaysJoinRecord || referencesACLSnapshot(plan.predicate)
	if !current && !historical {
		return ""
	}
	collection := plan.collection
	var joins string
	table := pgx.Identifier{"app", collection.TableName}.Sanitize()
	snapshot := eventSnapshotJSON(collection)
	if current {
		joins += `
 CROSS JOIN LATERAL jsonb_populate_record(NULL::` + table + `,COALESCE((SELECT to_jsonb(current_record) FROM ` + table + ` current_record WHERE current_record.id=event.record_id),` + snapshot + `)) ` + aclRecordAlias
	}
	if historical {
		joins += `
 CROSS JOIN LATERAL jsonb_populate_record(NULL::` + table + `,` + snapshot + `) ` + aclSnapshotAlias
	}
	return joins
}

// aclRecordAlias names the current row, or the event snapshot after deletion,
// as seen by compiled rules and filters.
const aclRecordAlias = "acl_record"

// aclSnapshotAlias names the event-time snapshot the payload is built from.
// Record rules must pass for it as well as for acl_record.
const aclSnapshotAlias = "acl_snapshot"

// eventSnapshotJSON is the event-time row as jsonb, safe to cast to the
// current table row type. The outbox snapshot omits relation columns, so each
// single relation's stored internal target ID is restored from the envelope's
// relation metadata; a legacy envelope without it leaves the column NULL, so
// rules that depend on it fail closed. Multiple relations live in edge tables
// keyed by the record ID and are therefore read as they are now.
//
// A field dropped and added back with another type reuses its column name, so
// an older snapshot can hold a value the column type no longer accepts. Each
// column whose type can reject a JSON value therefore keeps the value only
// when pg_input_is_valid accepts the text jsonb_populate_record would convert;
// otherwise it reads as NULL and rules that use it fail closed instead of the
// whole replay query failing.
func eventSnapshotJSON(collection schema.Collection) string {
	pairs := make([]string, 0)
	for _, field := range collection.Fields {
		if field.Type == schema.TypeRelation {
			if field.Relation == nil || field.Relation.Cardinality != schema.RelationSingle {
				continue
			}
			target := `outbox.envelope->'relations'->` + sqlStringLiteral(field.ID.String()) + `->'ids'->0`
			pairs = append(pairs, sqlStringLiteral(field.ColumnName)+`,`+guardedSnapshotValue(target, target+`#>>'{}'`, "uuid"))
			continue
		}
		columnType, guarded := snapshotGuardType(field.Type)
		if !guarded {
			continue
		}
		key := sqlStringLiteral(field.ColumnName)
		pairs = append(pairs, key+`,`+guardedSnapshotValue(`outbox.record_snapshot->`+key, `outbox.record_snapshot->>`+key, columnType))
	}
	if len(pairs) == 0 {
		return "outbox.record_snapshot"
	}
	// jsonb_build_object takes at most 100 arguments.
	objects := make([]string, 0, len(pairs)/50+1)
	for start := 0; start < len(pairs); start += 50 {
		end := min(start+50, len(pairs))
		objects = append(objects, "jsonb_build_object("+strings.Join(pairs[start:end], ",")+")")
	}
	return `(CASE WHEN jsonb_typeof(outbox.record_snapshot)='object' THEN outbox.record_snapshot||` + strings.Join(objects, "||") + ` ELSE outbox.record_snapshot END)`
}

// guardedSnapshotValue keeps the jsonb value only when its text form is valid
// input for columnType. jsonb_populate_record converts a scalar column from
// the unquoted string or the JSON text of any other value, which is what ->>
// and #>>'{}' return.
func guardedSnapshotValue(value, text, columnType string) string {
	return `CASE WHEN pg_input_is_valid(` + text + `,` + sqlStringLiteral(columnType) + `) THEN ` + value + ` END`
}

// snapshotGuardType is the column type of a field whose column can reject a
// JSON value. Text and jsonb columns accept every JSON value, and file fields
// have no column.
func snapshotGuardType(fieldType schema.FieldType) (string, bool) {
	switch fieldType {
	case schema.TypeBoolean, schema.TypeInteger, schema.TypeBigInt, schema.TypeNumeric, schema.TypeUUID:
		return string(fieldType), true
	case schema.TypeTimestampTZ, schema.TypeAutoDate:
		return "timestamptz", true
	default:
		return "", false
	}
}

func sqlStringLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// referencesACLSnapshot is referencesACLRecord for the snapshot alias.
func referencesACLSnapshot(sql string) bool {
	return strings.Contains(sql, aclSnapshotAlias)
}

// referencesACLRecord reports whether compiled SQL may read the acl_record
// row. It is deliberately a plain substring test: any occurrence, quoted,
// qualified or not, keeps the join. Values are always bound as parameters, so
// user input cannot add or remove an occurrence; a false positive only costs
// the join that every event query used to perform. Without a reference the
// one-row-per-event join cannot change which events match or their order.
func referencesACLRecord(sql string) bool {
	return strings.Contains(sql, aclRecordAlias)
}

func validateEventFields(collection schema.Collection, principal identity.Subject, requested string) error {
	if requested == "" {
		return nil
	}
	projection, err := query.CompileProjection(requested)
	if err != nil {
		return err
	}
	available := make(map[string]schema.Field, len(collection.Fields))
	for _, field := range collection.Fields {
		available[field.Name] = field
	}
	for _, root := range projection.RootFields() {
		switch root {
		case "*", "expand", "id", "collectionId", "collectionName", "created", "updated", "created_at", "updated_at":
			continue
		}
		field, ok := available[root]
		if !ok {
			return queryFieldValidation("unknown_field")
		}
		if field.Hidden && principal.Kind != identity.Administrator {
			return queryFieldValidation("hidden_field")
		}
	}
	return nil
}

func queryFieldValidation(code string) error {
	return &query.ValidationError{Details: []query.ValidationDetail{{Field: "fields", Code: code}}}
}

func relationFilterUnsupported(err error) bool {
	var validationError *query.ValidationError
	if !errors.As(err, &validationError) {
		return false
	}
	for _, detail := range validationError.Details {
		if detail.Field == "filter" && detail.Code == "relation_filter_unsupported" {
			return true
		}
	}
	return false
}
