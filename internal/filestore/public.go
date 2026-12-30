package filestore

import (
	"context"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

// OpenPublic opens an explicitly public file field. It never accepts a token
// and still resolves the file and field policy transactionally, so changing a
// field back to protected immediately revokes public URLs.
func (s *Service) OpenPublic(ctx context.Context, id uuid.UUID, variant Variant) (File, io.ReadCloser, error) {
	file, err := s.authorizePublicOpen(ctx, id, variant)
	if err != nil {
		return File{}, nil, err
	}
	return s.openAuthorizedObject(ctx, file, identity.Subject{Kind: identity.Anonymous}, variant)
}

func (s *Service) authorizePublicOpen(ctx context.Context, id uuid.UUID, variant Variant) (File, error) {
	if id == uuid.Nil || !validVariant(variant) {
		return File{}, ErrInvalid
	}
	return s.checkedReadyFile(ctx, id, func(tx pgx.Tx, file File) error {
		policy, err := s.resolvedPolicy(ctx, tx, identity.Subject{Kind: identity.Anonymous}, file.CollectionID, file.RecordID, file.Field, OperationRead)
		if err != nil {
			return err
		}
		if *policy.Protected || policy.Hidden || !policy.allowsVariant(variant) {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Service) OpenPublicRange(ctx context.Context, id uuid.UUID, variant Variant, requested ByteRange) (File, RangeRead, error) {
	file, err := s.authorizePublicOpen(ctx, id, variant)
	if err != nil {
		return File{}, RangeRead{}, err
	}
	return s.openAuthorizedRange(ctx, file, identity.Subject{Kind: identity.Anonymous}, variant, requested)
}
