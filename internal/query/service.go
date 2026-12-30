package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/cursor"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

var (
	ErrCollectionNotFound = errors.New("collection not found")
	ErrRecordNotFound     = errors.New("record not found")
)

const (
	cursorTTL              = membership.CursorTTL
	maximumRecordPageBytes = 48<<20 + 4<<10
)

type RecordPage struct {
	Items      []map[string]any `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
	// TotalItems answers ListRequest.Total: the matching records, counted up to
	// maximumListTotal; TotalCapped reports that more exist.
	TotalItems  *int64 `json:"totalItems,omitempty"`
	TotalCapped bool   `json:"totalCapped,omitempty"`
}

// maximumListTotal bounds the opt-in native count so a page view never scans a
// large collection to the end.
const maximumListTotal = 10000

type Record = recordartifact.Record

type Service struct {
	pool             *database.Pool
	schemas          *schema.Service
	cursors          *cursor.Codec
	expandLimits     expandLimits
	resolveTraversal func(context.Context, pgx.Tx, uuid.UUID) (membership.Traversal, error)
	logger           *slog.Logger
	recorder         observability.Recorder
	countPageHook    func()
}

func NewService(pool *database.Pool, schemas *schema.Service, cursorSecret []byte, logger *slog.Logger, recorder observability.Recorder) *Service {
	return &Service{
		pool: pool, schemas: schemas, cursors: cursor.NewCodec(cursorSecret),
		expandLimits: defaultExpandLimits, resolveTraversal: membership.ResolveTraversal, logger: logger, recorder: recorder,
	}
}

func (s *Service) List(ctx context.Context, request ListRequest) (RecordPage, error) {
	result, err := s.readList(ctx, request, s.inTxCatalog)
	return result.page, err
}

// ListPinned uses a catalog which the caller already pinned on this transaction.
func (s *Service) ListPinned(ctx context.Context, tx pgx.Tx, catalog schema.Catalog, request ListRequest, projectWire func([]map[string]any) (bool, error)) (RecordPage, error) {
	request.projectWire = projectWire
	result, err := s.readList(ctx, request, pinnedCatalogReader(tx, catalog))
	return result.page, err
}

// Count evaluates the same filter and access plan as List inside one
// repeatable-read transaction. PostgreSQL aggregates the result without
// materializing records, hydrating relations, or issuing page cursors.
func (s *Service) Count(ctx context.Context, request ListRequest) (total int64, err error) {
	filterNode, sortKeys, err := s.parseListRequest(request)
	if err != nil {
		return 0, err
	}
	err = s.inTxCatalog(ctx, func(tx pgx.Tx, catalog schema.Catalog, collection schema.Collection) error {
		ctx := withReadPolicies(ctx, request.Principal)
		plan, err := s.planRead(ctx, tx, catalog, collection, request, filterNode, sortKeys)
		if err != nil {
			return err
		}
		if s.countPageHook != nil {
			s.countPageHook()
		}
		total, err = s.countPlanInTx(ctx, tx, collection, plan, 0)
		return err
	}, request.Collection)
	return total, err
}

// List, Count and offset pagination validate the same grammar before opening
// a transaction. Compatibility flags are set by the caller before parsing.
func (s *Service) parseListRequest(request ListRequest) (filterNode, []SortKey, error) {
	if err := s.ready(); err != nil {
		return nil, nil, err
	}
	if !request.Principal.Valid() {
		return nil, nil, validation("principal", "invalid")
	}
	filter, err := parseListFilter(request)
	if err != nil {
		return nil, nil, err
	}
	keys, err := parseSort(request.Sort)
	return filter, keys, err
}

type catalogReader func(context.Context, func(pgx.Tx, schema.Catalog, schema.Collection) error, string) error

func pinnedCatalogReader(tx pgx.Tx, catalog schema.Catalog) catalogReader {
	return func(ctx context.Context, operation func(pgx.Tx, schema.Catalog, schema.Collection) error, collectionName string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		collection, ok := catalog.Collections[collectionName]
		if !ok {
			return ErrCollectionNotFound
		}
		return operation(tx, catalog, collection)
	}
}

func (s *Service) inTxCatalog(ctx context.Context, operation func(pgx.Tx, schema.Catalog, schema.Collection) error, collectionName string) error {
	if err := s.ready(); err != nil {
		return err
	}
	run := func(tx pgx.Tx) error {
		catalog, err := s.schemas.EnsureCurrent(ctx, tx)
		if err != nil {
			return err
		}
		collection, ok := catalog.Collections[collectionName]
		if !ok {
			return ErrCollectionNotFound
		}
		return operation(tx, catalog, collection)
	}
	if tx, borrowed, err := s.pool.BorrowedTransaction(ctx); err != nil {
		return err
	} else if borrowed {
		return run(tx)
	}
	return database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), run)
	}, func(cause database.RetryCause, exhausted bool) {
		s.record(ctx, observability.TransactionRetryEvent(cause, exhausted))
		if s.logger == nil {
			return
		}
		message := "retrying record transaction"
		if exhausted {
			message = "record transaction retries exhausted"
		}
		s.logger.WarnContext(ctx, message, "cause", cause)
	})
}

func (s *Service) record(ctx context.Context, event observability.Event) {
	if s != nil && s.recorder != nil {
		s.recorder.Record(ctx, event)
	}
}

func (s *Service) ready() error {
	if s == nil || s.pool == nil || s.schemas == nil || s.cursors == nil || s.resolveTraversal == nil {
		return errors.New("record service is unavailable")
	}
	return nil
}

func recordSortValues(keys []SortKey, record map[string]any) ([]json.RawMessage, error) {
	values := make([]json.RawMessage, 0, len(keys))
	for _, key := range keys {
		value, present := record[key.Field]
		if !present {
			return nil, errors.New("encode page cursor: missing sort value")
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode page cursor: %w", err)
		}
		values = append(values, raw)
	}
	return values, nil
}

func parseFilterRequest(filterText string) (filterNode, error) {
	if filterText == "" {
		return nil, nil
	}
	return parseFilter(filterText)
}

func recordQueryError(err error) error {
	if err == nil {
		return nil
	}
	var scanError *RecordScanError
	if !errors.As(err, &scanError) {
		return err
	}
	cause := scanError.diagnosticCause()
	if errors.Is(cause, pgx.ErrNoRows) {
		return ErrRecordNotFound
	}
	return cause
}

// NormalizeRecordError converts the deliberately opaque row-scan sentinel into
// the stable record-not-found error while keeping all other diagnostic causes
// out of public error strings. Transaction kernels that reuse the query codec
// should call this at their database boundary.
func NormalizeRecordError(err error) error { return recordQueryError(err) }
