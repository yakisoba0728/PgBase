// Package recordidentity maps exact collection-facing text record IDs to the
// UUIDs used by PgBase's physical tables and transactional sidecars.
package recordidentity

import (
	"context"
	"crypto/rand"
	"errors"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/yakisoba0728/PgBase/internal/fieldvalue"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

var (
	ErrInvalid  = errors.New("invalid record id")
	ErrConflict = errors.New("record id already exists")
	ErrNotFound = errors.New("record id not found")
)

const generatedAttempts = 16

type DB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Service struct{ random io.Reader }

func New(randomSource io.Reader) *Service {
	if randomSource == nil {
		randomSource = rand.Reader
	}
	return &Service{random: randomSource}
}

const reserveBaseSQL = `insert into pgbase_meta.record_identities(collection_id,collection_kind,scope_id,internal_id,external_id) values($1,'base',$1,$2,$3) ON CONFLICT DO NOTHING`

// Reserve binds a caller-provided external ID or generates one when omitted.
// It must run in the same transaction as the record insert.
func (s *Service) Reserve(ctx context.Context, db DB, collection schema.Collection, internal uuid.UUID, requested *string) (string, error) {
	if internal == uuid.Nil {
		return "", ErrInvalid
	}
	if collection.RecordID.Kind != schema.RecordIDText {
		return requestedUUID(internal, requested)
	}
	binding := reservation{statement: reserveBaseSQL, collectionID: collection.ID, internal: internal}
	return s.reserveText(ctx, db, binding, collection.RecordID, requested)
}

func requestedUUID(internal uuid.UUID, requested *string) (string, error) {
	public := internal.String()
	if requested != nil && *requested != public {
		return "", ErrInvalid
	}
	return public, nil
}

type reservation struct {
	statement              string
	collectionID, internal uuid.UUID
}

func (r reservation) insert(ctx context.Context, db DB, external string) error {
	tag, err := db.Exec(ctx, r.statement, r.collectionID, r.internal, external)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

// Both identity scopes validate exact text before insertion. Only generated
// values can be retried after a collision.
func (s *Service) reserveText(ctx context.Context, db DB, binding reservation, policy schema.RecordIDPolicy, requested *string) (string, error) {
	store := func(value string) (string, error) {
		if schema.ValidateRecordIDValue(policy, value) != "" {
			return "", ErrInvalid
		}
		if err := binding.insert(ctx, db, value); err != nil {
			return "", err
		}
		return value, nil
	}
	if requested != nil {
		return store(*requested)
	}
	if policy.AutogeneratePattern == "" {
		return "", ErrInvalid
	}
	for range generatedAttempts {
		candidate, err := fieldvalue.RandomStringByPattern(s.random, policy.AutogeneratePattern)
		if err != nil {
			return "", ErrInvalid
		}
		if public, err := store(candidate); !errors.Is(err, ErrConflict) {
			return public, err
		}
	}
	return "", ErrConflict
}

func identityCollectionID(collection schema.Collection) uuid.UUID {
	return collection.AccessCollectionID()
}

func parsePublicUUID(public string) (uuid.UUID, error) {
	id, err := uuid.Parse(public)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, ErrInvalid
	}
	return id, nil
}

func (s *Service) Resolve(ctx context.Context, db DB, collection schema.Collection, public string) (uuid.UUID, error) {
	if collection.RecordID.Kind != schema.RecordIDText {
		return parsePublicUUID(public)
	}
	if schema.ValidateRecordIDValue(collection.RecordID, public) != "" {
		return uuid.Nil, ErrInvalid
	}
	var id uuid.UUID
	err := db.QueryRow(ctx, `select internal_id from pgbase_meta.record_identities where collection_kind='base' and collection_id=$1 and scope_id=$1 and external_id=$2`, identityCollectionID(collection), public).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

func (s *Service) ResolveMany(ctx context.Context, db DB, collection schema.Collection, public []string) ([]uuid.UUID, error) {
	ids, err := s.LookupMany(ctx, db, collection, public)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if id == uuid.Nil {
			return nil, ErrNotFound
		}
	}
	return ids, nil
}

// LookupMany preserves input order and leaves a zero UUID for an absent text ID.
// ResolveMany is the strict variant used by mutation inputs.
func (s *Service) LookupMany(ctx context.Context, db DB, collection schema.Collection, public []string) ([]uuid.UUID, error) {
	if len(public) == 0 {
		return []uuid.UUID{}, nil
	}
	if collection.RecordID.Kind != schema.RecordIDText {
		result := make([]uuid.UUID, len(public))
		for i, value := range public {
			id, err := parsePublicUUID(value)
			if err != nil {
				return nil, err
			}
			result[i] = id
		}
		return result, nil
	}
	for _, value := range public {
		if schema.ValidateRecordIDValue(collection.RecordID, value) != "" {
			return nil, ErrInvalid
		}
	}
	rows, err := db.Query(ctx, `select identity.internal_id
		from unnest($2::text[]) with ordinality as input(external_id,ordinality)
		left join pgbase_meta.record_identities identity
		  on identity.collection_kind='base' and identity.collection_id=$1 and identity.scope_id=$1 and identity.external_id=input.external_id
		order by input.ordinality`, identityCollectionID(collection), public)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]uuid.UUID, 0, len(public))
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, uuid.UUID(id.Bytes))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) != len(public) {
		return nil, ErrNotFound
	}
	return result, nil
}

func (s *Service) Public(ctx context.Context, db DB, collection schema.Collection, internal uuid.UUID) (string, error) {
	if collection.RecordID.Kind != schema.RecordIDText {
		if internal == uuid.Nil {
			return "", ErrInvalid
		}
		return internal.String(), nil
	}
	var external string
	err := db.QueryRow(ctx, `select external_id from pgbase_meta.record_identities where collection_kind='base' and collection_id=$1 and internal_id=$2`, identityCollectionID(collection), internal).Scan(&external)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return external, err
}

// LoadPublicIDs resolves the distinct internal IDs in a mapped collection.
func LoadPublicIDs(ctx context.Context, db DB, kind string, collectionID uuid.UUID, ids map[uuid.UUID]string) error {
	if len(ids) == 0 {
		return nil
	}
	internalIDs := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		internalIDs = append(internalIDs, id)
	}
	rows, err := db.Query(ctx, `select internal_id,external_id from pgbase_meta.record_identities
		where collection_kind=$1 and collection_id=$2 and internal_id=any($3::uuid[])`, kind, collectionID, internalIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id uuid.UUID
		var external string
		if err := rows.Scan(&id, &external); err != nil {
			return err
		}
		ids[id] = external
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(internalIDs) {
		return ErrNotFound
	}
	return nil
}

func (s *Service) Forget(ctx context.Context, db DB, collection schema.Collection, internal uuid.UUID) error {
	if collection.RecordID.Kind != schema.RecordIDText {
		return nil
	}
	tag, err := db.Exec(ctx, `delete from pgbase_meta.record_identities where collection_kind='base' and collection_id=$1 and internal_id=$2`, identityCollectionID(collection), internal)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

// ForgetMany removes identities for records deleted by one relation cascade.
func (s *Service) ForgetMany(ctx context.Context, db DB, collection schema.Collection, internal []uuid.UUID) error {
	if collection.RecordID.Kind != schema.RecordIDText || len(internal) == 0 {
		return nil
	}
	tag, err := db.Exec(ctx, `DELETE FROM pgbase_meta.record_identities WHERE collection_kind='base' AND collection_id=$1 AND internal_id=ANY($2::uuid[])`, identityCollectionID(collection), internal)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(internal)) {
		return ErrNotFound
	}
	return nil
}
