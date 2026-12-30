package recordops

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/passwordfield"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/schema"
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

func (tags EntityTagSet) compatibility() Compatibility {
	if !tags.Present {
		return CompatibilityLastWriteWins
	}
	return CompatibilityNone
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
