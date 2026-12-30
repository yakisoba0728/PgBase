package filestore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
)

func (s *Service) Open(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant, token string) (File, io.ReadCloser, error) {
	file, err := s.authorizeOpen(ctx, principal, id, variant, token)
	if err != nil {
		return File{}, nil, err
	}
	return s.openAuthorizedObject(ctx, file, principal, variant)
}

func (s *Service) authorizeOpen(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant, token string) (File, error) {
	if !principal.Valid() || id == uuid.Nil || !validVariant(variant) {
		return File{}, ErrInvalid
	}
	if token != "" && !s.verifyToken(token, principal, id, variant, s.options.Now()) {
		return File{}, ErrDenied
	}
	return s.checkedReadyFile(ctx, id, func(tx pgx.Tx, file File) error {
		policy, err := s.authorizedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
		if err != nil {
			return err
		}
		if *policy.Protected && token == "" {
			return ErrDenied
		}
		if !policy.allowsVariant(variant) {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Service) OpenRange(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant, token string, requested ByteRange) (File, RangeRead, error) {
	file, err := s.authorizeOpen(ctx, principal, id, variant, token)
	if err != nil {
		return File{}, RangeRead{}, err
	}
	return s.openAuthorizedRange(ctx, file, principal, variant, requested)
}

func (s *Service) downloadKey(ctx context.Context, file File, principal identity.Subject, variant Variant) (string, error) {
	switch variant {
	case Original:
		return file.ObjectKey, nil
	case Thumbnail:
		if file.ThumbnailKey == "" {
			return "", ErrNotFound
		}
		return file.ThumbnailKey, nil
	}
	var key string
	event := &lifecycle.Event{Kind: "file.transform", Data: publicFileAccessEvent(file, principal, variant)}
	err := s.options.Hooks.Run(ctx, event, func() error {
		var err error
		key, err = s.variantObject(ctx, file, string(variant))
		return err
	})
	return key, err
}

func (s *Service) openAuthorizedObject(ctx context.Context, file File, principal identity.Subject, variant Variant) (File, io.ReadCloser, error) {
	file, result, err := s.openDownload(ctx, file, principal, variant, nil)
	return file, result.Body, err
}

func (s *Service) openAuthorizedRange(ctx context.Context, file File, principal identity.Subject, variant Variant, requested ByteRange) (File, RangeRead, error) {
	return s.openDownload(ctx, file, principal, variant, &requested)
}

// Begin after transformation and capability checks. Successful opens transfer
// the lifecycle callback to the stream. Failed opens finish it here.
func (s *Service) openDownload(ctx context.Context, file File, principal identity.Subject, variant Variant, requested *ByteRange) (File, RangeRead, error) {
	key, err := s.downloadKey(ctx, file, principal, variant)
	if err != nil {
		return File{}, RangeRead{}, err
	}
	ranges, ok := s.objects.(ObjectRangeStore)
	if requested != nil && !ok {
		return File{}, RangeRead{}, ErrInvalid
	}
	finish, err := s.options.Hooks.Begin(ctx, &lifecycle.Event{Kind: "file.download", Data: publicFileAccessEvent(file, principal, variant)})
	if err != nil {
		finish(err)
		return File{}, RangeRead{}, err
	}
	var result RangeRead
	if requested == nil {
		result.Body, err = s.objects.Open(ctx, key)
	} else {
		result, err = ranges.OpenRange(ctx, key, *requested)
	}
	if err != nil {
		finish(err)
		// An unsatisfiable range still carries the full size for HTTP 416.
		if requested == nil {
			return File{}, RangeRead{}, err
		}
		return File{}, result, err
	}
	if requested != nil && variant != Original {
		result.Prefix, err = readVariantPrefix(ctx, ranges, key)
		if err != nil {
			_ = result.Body.Close()
			finish(err)
			return File{}, RangeRead{}, err
		}
	}
	result.Body = newLifecycleReadCloser(ctx, result.Body, finish)
	return file, result, nil
}

func readVariantPrefix(ctx context.Context, store ObjectRangeStore, key string) ([]byte, error) {
	prefix, err := store.OpenRange(ctx, key, ByteRange{Start: 0, End: 511})
	if err != nil {
		return nil, err
	}
	defer func() { _ = prefix.Body.Close() }()
	return io.ReadAll(prefix.Body)
}

func (s *Service) MintDownloadToken(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant) (string, error) {
	if !principal.Valid() || id == uuid.Nil || !validVariant(variant) {
		return "", ErrInvalid
	}
	file, err := s.checkedReadyFile(ctx, id, func(tx pgx.Tx, file File) error {
		if variant == Thumbnail && file.ThumbnailKey == "" {
			return ErrNotFound
		}
		if variant != Original && variant != Thumbnail {
			policy, err := s.resolvedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
			if err != nil {
				return err
			}
			if !policy.allowsVariant(variant) {
				return ErrNotFound
			}
		}
		return s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
	})
	if err != nil {
		return "", err
	}
	var token string
	err = s.options.Hooks.Run(ctx, &lifecycle.Event{Kind: "file.token", Data: publicFileAccessEvent(file, principal, variant)}, func() error {
		token = s.signDownloadToken(principal, id, variant)
		return nil
	})
	return token, err
}

func (s *Service) signDownloadToken(principal identity.Subject, id uuid.UUID, variant Variant) string {
	payload := make([]byte, 0, 16+16+1+8)
	payload = append(payload, principal.ID[:]...)
	payload = append(payload, id[:]...)
	payload = append(payload, byte(len(variant)))
	payload = append(payload, variant...)
	expiry := make([]byte, 8)
	binary.BigEndian.PutUint64(expiry, uint64(s.options.Now().Add(s.options.TokenTTL).Unix()))
	payload = append(payload, expiry...)
	mac := hmac.New(sha256.New, s.options.TokenSecret)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(append(payload, mac.Sum(nil)...))
}

func (s *Service) verifyToken(token string, principal identity.Subject, id uuid.UUID, variant Variant, now time.Time) bool {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	minimum := 16 + 16 + 1 + 8 + sha256.Size
	if err != nil || len(raw) < minimum {
		return false
	}
	payload, supplied := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	mac := hmac.New(sha256.New, s.options.TokenSecret)
	_, _ = mac.Write(payload)
	if !hmac.Equal(supplied, mac.Sum(nil)) || !hmac.Equal(payload[:16], principal.ID[:]) || !hmac.Equal(payload[16:32], id[:]) {
		return false
	}
	length := int(payload[32])
	if len(payload) != 33+length+8 || string(payload[33:33+length]) != string(variant) {
		return false
	}
	expires := int64(binary.BigEndian.Uint64(payload[len(payload)-8:]))
	return expires >= now.Unix()
}
