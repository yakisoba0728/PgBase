// Package realtime delivers committed record mutations and replays them under
// the current collection policy. Cursors follow delivery commit order, never
// UUID or audit insertion order, which can precede a transaction's commit.
package realtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

var ErrCursorExpired = errors.New("realtime cursor expired")
var ErrCursorInvalid = errors.New("realtime cursor invalid")
var ErrRelationFilterRequiresCurrentRecord = errors.New("realtime relation filter requires current record")
var ErrInvalidRetention = errors.New("realtime outbox retention is shorter than the replay window")

const batchSize = 100

const publicIdentityLookup = `SELECT record_id FROM pgbase_meta.record_outbox WHERE collection_id=$1 AND envelope->'publicRecord'->>'id'=$2 ORDER BY created_at DESC LIMIT 1`

type Service struct {
	pool            *database.Pool
	logger          *slog.Logger
	schemas         *schema.Service
	ids             *recordidentity.Service
	recorder        observability.Recorder
	outboxRetention time.Duration
}

// SetRecorder sets where delivery maintenance reports bounded telemetry.
// Call it before Run.
func (s *Service) SetRecorder(recorder observability.Recorder) { s.recorder = recorder }

func NewService(pool *database.Pool, logger *slog.Logger, schemas ...*schema.Service) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	service := &Service{pool: pool, logger: logger, ids: recordidentity.New(nil)}
	if len(schemas) > 0 {
		service.schemas = schemas[0]
	}
	return service
}

type Event struct {
	Sequence   int64          `json:"-"`
	EventID    uuid.UUID      `json:"eventId"`
	Collection string         `json:"collection"`
	RecordID   uuid.UUID      `json:"-"`
	PublicID   string         `json:"recordId"`
	Operation  string         `json:"operation"`
	Version    int64          `json:"version"`
	Action     string         `json:"action,omitempty"`
	Record     map[string]any `json:"record,omitempty"`
}

type ReadRequest struct {
	Principal   identity.Subject
	Collection  string
	RecordID    uuid.UUID
	PublicID    string
	Filter      string
	Fields      string
	After       *int64
	RuleContext *accessrule.RequestContext
}

// Read checks current policy and active status for every batch. after=nil
// starts at the current head. An expired cursor fails explicitly: silently
// dropping events would leave clients with an incorrect local replica.
func (s *Service) Read(ctx context.Context, userID uuid.UUID, collection string, after *int64) ([]Event, int64, error) {
	events, cursor, err := s.ReadFor(ctx, ReadRequest{Principal: identity.Subject{Kind: identity.User, ID: userID}, Collection: collection, After: after})
	for index := range events {
		events[index].Action = ""
		events[index].Record = nil
	}
	return events, cursor, err
}

func (s *Service) ReadFor(ctx context.Context, request ReadRequest) ([]Event, int64, error) {
	if !request.Principal.Valid() {
		return nil, 0, recordaccess.ErrDenied
	}
	var events []Event
	var cursor int64
	err := s.WithReplaySnapshot(ctx, func(read ReplayLookup) error {
		var err error
		events, cursor, err = read(request)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return events, cursor, nil
}

type ReplayLookup func(ReadRequest) ([]Event, int64, error)

// WithReplaySnapshot shares catalog and cursor bounds for one delivery pass.
// The lookup must only be used synchronously during the callback.
func (s *Service) WithReplaySnapshot(ctx context.Context, visit func(ReplayLookup) error) error {
	if s == nil || s.schemas == nil {
		return recordaccess.ErrDenied
	}
	// Schema and policy row locks write lock WAL. This transaction changes no
	// data, so releasing it does not need to wait for the WAL flush.
	options := pgx.TxOptions{BeginQuery: "begin isolation level repeatable read; set local synchronous_commit = off"}
	return s.pool.InTx(ctx, options, func(tx pgx.Tx) error {
		return s.replayInTx(ctx, tx, visit)
	})
}

func (s *Service) replayInTx(ctx context.Context, tx pgx.Tx, visit func(ReplayLookup) error) error {
	catalog, err := s.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return err
	}
	snapshot := &replaySnapshot{service: s, tx: tx, catalog: catalog}
	if err := tx.QueryRow(ctx, `SELECT floor_sequence,GREATEST(floor_sequence,COALESCE((SELECT max(sequence) FROM pgbase_meta.realtime_events),0)) FROM pgbase_meta.realtime_retention WHERE singleton`).Scan(&snapshot.floor, &snapshot.head); err != nil {
		return err
	}
	return visit(func(request ReadRequest) ([]Event, int64, error) {
		return snapshot.read(ctx, request)
	})
}

// replaySnapshot is one delivery pass's repeatable-read transaction. Topics
// of the same collection share their admission check, rules and identity
// resolution: the admission and rule rows are held FOR SHARE until commit and
// every other read uses the same snapshot, so a repeated lookup in this
// transaction can only return the result already observed. Only successful
// lookups are reused; every pass begins with empty caches.
type replaySnapshot struct {
	service     *Service
	tx          pgx.Tx
	catalog     schema.Catalog
	floor, head int64

	admitted  map[replayAdmissionKey]bool
	rules     map[uuid.UUID]replayRules
	recordIDs map[replayRecordKey]uuid.UUID

	// alwaysJoinRecord restores the unconditional acl_record join. Tests use it
	// to compare the gated statement with the original one.
	alwaysJoinRecord bool
}

type replayAdmissionKey struct {
	collection uuid.UUID
	principal  identity.Subject
}

type replayRecordKey struct {
	collection uuid.UUID
	public     string
}

type replayRules struct {
	rules    accessrule.Rules
	revision int64
}

func (r *replaySnapshot) authorize(ctx context.Context, collection uuid.UUID, principal identity.Subject) error {
	key := replayAdmissionKey{collection: collection, principal: principal}
	if r.admitted[key] {
		return nil
	}
	if err := recordaccess.AuthorizeSubject(ctx, r.tx, collection, principal, "list"); err != nil {
		return err
	}
	if r.admitted == nil {
		r.admitted = make(map[replayAdmissionKey]bool)
	}
	r.admitted[key] = true
	return nil
}

func (r *replaySnapshot) loadRules(ctx context.Context, collection uuid.UUID) (accessrule.Rules, int64, error) {
	if loaded, ok := r.rules[collection]; ok {
		return loaded.rules, loaded.revision, nil
	}
	rules, revision, err := recordaccess.LoadRules(ctx, r.tx, collection)
	if err != nil {
		return accessrule.Rules{}, 0, err
	}
	if r.rules == nil {
		r.rules = make(map[uuid.UUID]replayRules)
	}
	r.rules[collection] = replayRules{rules: rules, revision: revision}
	return rules, revision, nil
}

func (r *replaySnapshot) resolve(ctx context.Context, collection schema.Collection, public string) (uuid.UUID, error) {
	key := replayRecordKey{collection: collection.ID, public: public}
	if id, ok := r.recordIDs[key]; ok {
		return id, nil
	}
	id, err := r.service.ids.Resolve(ctx, r.tx, collection, public)
	if errors.Is(err, recordidentity.ErrNotFound) {
		err = r.tx.QueryRow(ctx, publicIdentityLookup, collection.ID, public).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			err = recordidentity.ErrNotFound
		}
	}
	if err != nil {
		return uuid.Nil, err
	}
	if r.recordIDs == nil {
		r.recordIDs = make(map[replayRecordKey]uuid.UUID)
	}
	r.recordIDs[key] = id
	return id, nil
}

func (r *replaySnapshot) read(ctx context.Context, request ReadRequest) ([]Event, int64, error) {
	if !request.Principal.Valid() {
		return nil, 0, recordaccess.ErrDenied
	}
	collection, ok := r.catalog.Collections[request.Collection]
	if !ok {
		return nil, 0, recordaccess.ErrDenied
	}
	if err := r.authorize(ctx, collection.ID, request.Principal); err != nil {
		return nil, 0, err
	}

	// Even an idle or expired subscription must observe policy, identity and
	// option errors first. Only build the SQL and allocate a page for a read.
	plan, err := r.prepareEventQuery(ctx, request, collection)
	if err != nil {
		return nil, 0, err
	}
	cursor, read, err := r.replayCursor(request.After)
	if err != nil {
		return nil, 0, err
	}
	if !read {
		return []Event{}, cursor, nil
	}

	statement, args := plan.statement(cursor)
	rows, err := r.tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, err
	}
	// Drain and close the rows before legacy identity and relation lookups
	// reuse this transaction's connection.
	pending, err := pgx.CollectRows(rows, scanPendingEvent)
	if err != nil {
		return nil, 0, err
	}
	events, err := r.projectEvents(ctx, collection, request, pending)
	if err != nil {
		return nil, 0, err
	}
	if len(events) < batchSize {
		return events, r.head, nil
	}
	return events, events[len(events)-1].Sequence, nil
}

func (r *replaySnapshot) replayCursor(after *int64) (int64, bool, error) {
	if after == nil {
		return r.head, false, nil
	}
	cursor := *after
	switch {
	case cursor < r.floor:
		return 0, false, ErrCursorExpired
	case cursor > r.head || cursor < 0:
		return 0, false, ErrCursorInvalid
	default:
		return cursor, cursor < r.head, nil
	}
}

// AllowsApplicationBroadcast permits payloads without a record envelope only
// when the current collection list and view rules are explicitly public.
func (s *Service) AllowsApplicationBroadcast(ctx context.Context, request ReadRequest) (bool, error) {
	if s == nil || s.schemas == nil || !request.Principal.Valid() {
		return false, recordaccess.ErrDenied
	}
	allowed := false
	err := s.pool.InTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		catalog, err := s.schemas.EnsureCurrent(ctx, tx)
		if err != nil {
			return err
		}
		collection, ok := catalog.Collections[request.Collection]
		if !ok {
			return recordaccess.ErrDenied
		}
		if err := recordaccess.AuthorizeSubject(ctx, tx, collection.ID, request.Principal, "list"); err != nil {
			return err
		}
		rules, revision, err := recordaccess.LoadRules(ctx, tx, collection.ID)
		if err != nil {
			return err
		}
		allowed = revision != 0 && applicationBroadcastRulePublic(rules.List) && applicationBroadcastRulePublic(rules.View)
		return nil
	})
	return allowed, err
}

func applicationBroadcastRulePublic(rule accessrule.Rule) bool {
	return rule.Op == "allow"
}
