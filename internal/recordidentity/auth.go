package recordidentity

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const reserveAuthSQL = `insert into pgbase_meta.record_identities(collection_id,collection_kind,scope_id,internal_id,external_id) values($1,'auth','00000000-0000-0000-0000-000000000000',$2,$3) ON CONFLICT DO NOTHING`

// ReserveAuth registers every auth principal, including UUID-policy records,
// in the shared auth scope. This makes mixed UUID/text collisions visible to
// one database uniqueness constraint across every auth collection.
func (s *Service) ReserveAuth(ctx context.Context, db DB, collectionID, internal uuid.UUID, policy schema.RecordIDPolicy, requested *string) (string, error) {
	if collectionID == uuid.Nil || internal == uuid.Nil {
		return "", ErrInvalid
	}
	binding := reservation{statement: reserveAuthSQL, collectionID: collectionID, internal: internal}
	if policy.Kind == schema.RecordIDText {
		return s.reserveText(ctx, db, binding, policy, requested)
	}
	public, err := requestedUUID(internal, requested)
	if err != nil {
		return "", err
	}
	return public, binding.insert(ctx, db, public)
}

func (s *Service) ResolveAuth(ctx context.Context, db DB, collectionID uuid.UUID, policy schema.RecordIDPolicy, public string) (uuid.UUID, error) {
	if collectionID == uuid.Nil || public == "" {
		return uuid.Nil, ErrInvalid
	}
	if policy.Kind == schema.RecordIDText && schema.ValidateRecordIDValue(policy, public) != "" {
		return uuid.Nil, ErrInvalid
	}
	if policy.Kind != schema.RecordIDText {
		if _, err := parsePublicUUID(public); err != nil {
			return uuid.Nil, ErrInvalid
		}
	}
	var internal uuid.UUID
	err := db.QueryRow(ctx, `select internal_id from pgbase_meta.record_identities where collection_kind='auth' and collection_id=$1 and scope_id='00000000-0000-0000-0000-000000000000' and external_id=$2`, collectionID, public).Scan(&internal)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return internal, err
}

func (s *Service) PublicAuth(ctx context.Context, db DB, collectionID, internal uuid.UUID) (string, error) {
	if collectionID == uuid.Nil || internal == uuid.Nil {
		return "", ErrInvalid
	}
	var external string
	err := db.QueryRow(ctx, `select external_id from pgbase_meta.record_identities where collection_kind='auth' and collection_id=$1 and internal_id=$2`, collectionID, internal).Scan(&external)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return external, err
}
