package filestore

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

func (s *Service) policy(ctx context.Context, tx pgx.Tx, collectionID uuid.UUID, field string) (FieldPolicy, error) {
	protected := true
	policy := FieldPolicy{MaximumBytes: s.options.MaximumBytes, MaximumCount: 1, MimeTypes: append([]string(nil), s.options.AllowedTypes...), Protected: &protected}
	if s.options.Policy != nil {
		resolved, err := s.options.Policy(ctx, tx, collectionID, field)
		if err != nil {
			return FieldPolicy{}, err
		}
		if resolved.MaximumBytes > 0 {
			policy.MaximumBytes = min(resolved.MaximumBytes, s.options.MaximumBytes)
		}
		if resolved.MaximumCount > 0 {
			policy.MaximumCount = resolved.MaximumCount
		}
		if len(resolved.MimeTypes) > 0 {
			policy.MimeTypes = append([]string(nil), resolved.MimeTypes...)
		}
		policy.Thumbs = append([]string(nil), resolved.Thumbs...)
		policy.Required = resolved.Required
		policy.Hidden = resolved.Hidden
		if resolved.Protected != nil {
			policy.Protected = resolved.Protected
		}
	}
	return policy, nil
}

func (s *Service) authorizeField(ctx context.Context, tx pgx.Tx, principal identity.Subject, collectionID, recordID uuid.UUID, field string, operation Operation) error {
	_, err := s.authorizedPolicy(ctx, tx, principal, collectionID, recordID, field, operation)
	return err
}

// Return the same field policy that authorized this operation. A second
// lookup could observe different settings under Read Committed.
func (s *Service) authorizedPolicy(ctx context.Context, tx pgx.Tx, principal identity.Subject, collectionID, recordID uuid.UUID, field string, operation Operation) (FieldPolicy, error) {
	if policy, auth, err := s.authFieldPolicy(ctx, tx, principal, collectionID, recordID, field, operation); auth || err != nil {
		return policy, err
	}
	if err := s.authorize(ctx, tx, principal, collectionID, recordID, field, operation); err != nil {
		return FieldPolicy{}, err
	}
	policy, err := s.policy(ctx, tx, collectionID, field)
	if err != nil {
		return FieldPolicy{}, err
	}
	if policy.Hidden && principal.Kind != identity.Administrator {
		return FieldPolicy{}, ErrNotFound
	}
	return policy, nil
}

// Public downloads and token variant checks have their own access order.
func (s *Service) resolvedPolicy(ctx context.Context, tx pgx.Tx, principal identity.Subject, collectionID, recordID uuid.UUID, field string, operation Operation) (FieldPolicy, error) {
	if p, auth, err := s.authFieldPolicy(ctx, tx, principal, collectionID, recordID, field, operation); auth || err != nil {
		return p, err
	}
	return s.policy(ctx, tx, collectionID, field)
}

func (p FieldPolicy) allowsVariant(variant Variant) bool {
	return variant == Original || variant == Thumbnail || containsVariant(p.Thumbs, string(variant))
}
