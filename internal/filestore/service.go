package filestore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type Operation string

const (
	OperationRead  Operation = "read"
	OperationWrite Operation = "write"
)

type AuthorizeFunc func(context.Context, pgx.Tx, identity.Subject, uuid.UUID, uuid.UUID, string, Operation) error

type FieldPolicy struct {
	MaximumBytes int64
	MaximumCount int
	MimeTypes    []string
	Thumbs       []string
	Required     bool
	Hidden       bool
	// Nil preserves the secure default. A policy callback must explicitly opt
	// into public delivery with a false value.
	Protected *bool
}

type PolicyFunc func(context.Context, pgx.Tx, uuid.UUID, string) (FieldPolicy, error)

// RecordMetadataCatalog opts the built-in base record service into set-based
// administrator metadata. The catalog must remain pinned to the transaction.
type RecordMetadataCatalog func(context.Context, pgx.Tx, uuid.UUID) (schema.Collection, error)

type Options struct {
	MaximumBytes       int64
	MaximumImagePixels int64
	ThumbnailDimension int
	AllowedTypes       []string
	TokenSecret        []byte
	TokenTTL           time.Duration
	Now                func() time.Time
	Policy             PolicyFunc
	MetadataCatalog    RecordMetadataCatalog
	Hooks              *lifecycle.Registry
	// ImageDecodeMemoryBytes gives this service its own decode-memory budget.
	// Zero shares the process-wide DefaultImageDecodeMemoryBytes budget.
	ImageDecodeMemoryBytes int64
}

type Service struct {
	pool      *database.Pool
	objects   ObjectStore
	authorize AuthorizeFunc
	options   Options
	allowed   map[string]struct{}
	// imageBudget is nil when the process-wide budget applies.
	imageBudget *imageMemoryBudget
}

// SupportsRanges reports whether the configured object backend can select a
// byte range without reading the complete object.
func (s *Service) SupportsRanges() bool {
	if s == nil {
		return false
	}
	_, ok := s.objects.(ObjectRangeStore)
	return ok
}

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
	if _, auth, err := s.authFieldPolicy(ctx, tx, principal, collectionID, recordID, field, operation); auth {
		return err
	}
	if err := s.authorize(ctx, tx, principal, collectionID, recordID, field, operation); err != nil {
		return err
	}
	policy, err := s.policy(ctx, tx, collectionID, field)
	if err != nil {
		return err
	}
	if policy.Hidden && principal.Kind != identity.Administrator {
		return ErrNotFound
	}
	return nil
}

func (s *Service) resolvedPolicy(ctx context.Context, tx pgx.Tx, principal identity.Subject, collectionID, recordID uuid.UUID, field string, operation Operation) (FieldPolicy, error) {
	if p, auth, err := s.authFieldPolicy(ctx, tx, principal, collectionID, recordID, field, operation); auth {
		return p, err
	}
	return s.policy(ctx, tx, collectionID, field)
}

func (s *Service) Run(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if _, err := s.SweepPending(ctx, s.options.Now().Add(-15*time.Minute), 100); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		for {
			worked, err := s.DrainOne(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				break
			}
			if !worked || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

type Upload struct {
	CollectionID uuid.UUID
	RecordID     uuid.UUID
	Field        string
	Filename     string
	ContentType  string
	Size         int64
	SHA256       [32]byte
	Body         io.Reader
}

type File struct {
	ID           uuid.UUID
	CollectionID uuid.UUID
	RecordID     uuid.UUID
	OwnerID      uuid.UUID
	Field        string
	Filename     string
	ContentType  string
	Size         int64
	SHA256       [32]byte
	ObjectKey    string
	ThumbnailKey string
	CreatedAt    time.Time
	ReadyAt      time.Time
	// Public is a current list-time policy observation. Downloads always
	// reauthorize; this flag is never persisted as authority.
	Public bool
}

type FileEvent struct {
	File      File
	Principal identity.Subject
	Staged    bool
}

// FileAccessEvent is the credential-free read boundary. File identity and
// principal are observations of completed authorization; changing either does
// not change the storage operation. Variant is also observational so a hook
// cannot turn an authorized request into a different rendition.
type FileAccessEvent struct {
	FileID       uuid.UUID
	CollectionID uuid.UUID
	RecordID     uuid.UUID
	Field        string
	Filename     string
	ContentType  string
	Size         int64
	Principal    identity.Subject
	Variant      Variant
}

func publicFileAccessEvent(file File, principal identity.Subject, variant Variant) *FileAccessEvent {
	return &FileAccessEvent{FileID: file.ID, CollectionID: file.CollectionID, RecordID: file.RecordID, Field: file.Field, Filename: file.Filename, ContentType: file.ContentType, Size: file.Size, Principal: principal, Variant: variant}
}

type Variant string

const (
	Original  Variant = "original"
	Thumbnail Variant = "thumbnail"
)

// OpenObject is the read-only backup seam for keys obtained from a trusted,
// transactionally consistent metadata inventory.
func (s *Service) OpenObject(ctx context.Context, key string) (io.ReadCloser, error) {
	if !storedObjectKey.MatchString(key) {
		return nil, ErrInvalid
	}
	return s.objects.Open(ctx, key)
}

func NewService(pool *database.Pool, objects ObjectStore, authorize AuthorizeFunc, options Options) (*Service, error) {
	if pool == nil || objects == nil || authorize == nil || options.MaximumBytes < 1 || options.MaximumImagePixels < 1 || options.ThumbnailDimension < 1 || len(options.TokenSecret) < 32 || options.TokenTTL <= 0 || options.TokenTTL > 15*time.Minute || options.ImageDecodeMemoryBytes < 0 {
		return nil, ErrInvalid
	}
	allowed := make(map[string]struct{}, len(options.AllowedTypes))
	for _, contentType := range options.AllowedTypes {
		if contentType == "" || strings.TrimSpace(contentType) != contentType {
			return nil, ErrInvalid
		}
		allowed[contentType] = struct{}{}
	}
	if len(allowed) == 0 {
		return nil, ErrInvalid
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	service := &Service{pool: pool, objects: objects, authorize: authorize, options: options, allowed: allowed}
	if options.ImageDecodeMemoryBytes > 0 {
		service.imageBudget = newImageMemoryBudget(options.ImageDecodeMemoryBytes)
	}
	return service, nil
}

var fieldPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func (s *Service) Upload(ctx context.Context, principal identity.Subject, input Upload) (File, error) {
	ctx, release, err := s.beginStorageOperation(ctx)
	if err != nil {
		return File{}, err
	}
	defer release()
	event := &lifecycle.Event{Kind: "file.upload", Data: &FileEvent{File: File{CollectionID: input.CollectionID, RecordID: input.RecordID, Field: input.Field, Filename: input.Filename, ContentType: input.ContentType, Size: input.Size, SHA256: input.SHA256}, Principal: principal}}
	var output File
	err = s.options.Hooks.Run(ctx, event, func() error {
		var err error
		output, err = s.upload(ctx, principal, input)
		if err == nil {
			event.Data.(*FileEvent).File = output
		}
		return err
	})
	return output, err
}

func (s *Service) upload(ctx context.Context, principal identity.Subject, input Upload) (File, error) {
	if !principal.Valid() || input.CollectionID == uuid.Nil || input.RecordID == uuid.Nil || !fieldPattern.MatchString(input.Field) || !validFilename(input.Filename) || input.Body == nil || input.Size < 0 {
		return File{}, ErrInvalid
	}
	if input.Size > s.options.MaximumBytes {
		return File{}, ErrTooLarge
	}
	if _, ok := s.allowed[input.ContentType]; !ok {
		return File{}, ErrInvalid
	}
	now := s.options.Now().UTC()
	file := File{ID: uuid.New(), CollectionID: input.CollectionID, RecordID: input.RecordID, Field: input.Field, Filename: input.Filename, ContentType: input.ContentType, Size: input.Size, SHA256: input.SHA256, CreatedAt: now}
	if principal.Kind == identity.User {
		file.OwnerID = principal.ID
	}
	file.ObjectKey = "objects/" + uuid.NewString()
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := s.authorizeField(ctx, tx, principal, input.CollectionID, input.RecordID, input.Field, OperationWrite); err != nil {
			return err
		}
		policy, err := s.resolvedPolicy(ctx, tx, principal, input.CollectionID, input.RecordID, input.Field, OperationWrite)
		if err != nil {
			return err
		}
		if input.Size > policy.MaximumBytes {
			return ErrTooLarge
		}
		if !mimeAllowed(input.ContentType, policy.MimeTypes) {
			return ErrInvalid
		}
		// Serialize membership changes for this record field so concurrent
		// uploads cannot both observe capacity and exceed MaximumCount.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, input.CollectionID.String()+"/"+input.RecordID.String()+"/"+input.Field); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, uploadCapacityCountSQL, input.CollectionID, input.RecordID, input.Field).Scan(&count); err != nil {
			return err
		}
		if count >= policy.MaximumCount {
			return ErrTooMany
		}
		var auth bool
		if e := tx.QueryRow(ctx, `select exists(select 1 from pgbase_meta.auth_collections where id=$1)`, file.CollectionID).Scan(&auth); e != nil {
			return e
		}
		if auth {
			_, err = tx.Exec(ctx, `INSERT INTO pgbase_meta.record_files (id,auth_collection_id,auth_user_id,owner_id,field_name,filename,content_type,size_bytes,sha256,object_key,status,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',$11)`, file.ID, file.CollectionID, file.RecordID, nullableUUID(file.OwnerID), file.Field, file.Filename, file.ContentType, file.Size, file.SHA256[:], file.ObjectKey, now)
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO pgbase_meta.record_files
			(id,collection_id,record_id,owner_id,field_name,filename,content_type,size_bytes,sha256,object_key,status,created_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',$11)`, file.ID, file.CollectionID, file.RecordID, nullableUUID(file.OwnerID), file.Field, file.Filename, file.ContentType, file.Size, file.SHA256[:], file.ObjectKey, now)
		return err
	})
	if err != nil {
		return File{}, err
	}

	if err := s.writeVerifiedUpload(ctx, file, input.Body); err != nil {
		s.failUpload(context.WithoutCancel(ctx), file)
		return File{}, err
	}

	thumbnail, err := s.buildThumbnail(ctx, file)
	if err != nil {
		s.failUpload(context.WithoutCancel(ctx), file)
		return File{}, err
	}
	if len(thumbnail) != 0 {
		file.ThumbnailKey = "thumbnails/" + uuid.NewString()
		// Record the key on the pending row before writing it, as the original
		// object's key already is. SweepPending, failUpload and a record or
		// field deletion then always find the thumbnail, even if this process
		// dies between the Put and the ready transaction.
		tag, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.record_files SET thumbnail_object_key=$2 WHERE id=$1 AND status='pending'`, file.ID, file.ThumbnailKey)
		if err == nil && tag.RowsAffected() != 1 {
			err = ErrNotFound
		}
		if err != nil {
			s.failUpload(context.WithoutCancel(ctx), file)
			return File{}, err
		}
		if err := putObject(ctx, s.objects, file.ThumbnailKey, bytes.NewReader(thumbnail), int64(len(thumbnail))); err != nil {
			s.failUpload(context.WithoutCancel(ctx), file)
			return File{}, err
		}
	}
	file.ReadyAt = s.options.Now().UTC()
	err = s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := s.guardStoragePublication(ctx, tx); err != nil {
			return err
		}
		if err := s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE pgbase_meta.record_files SET status='ready',thumbnail_object_key=$2,ready_at=$3
			WHERE id=$1 AND status='pending'`, file.ID, nullableString(file.ThumbnailKey), file.ReadyAt)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		s.failUpload(context.WithoutCancel(ctx), file)
		return File{}, err
	}
	return file, nil
}

// uploadCapacityCountSQL counts the pending and ready files of one record
// field. Each status is counted separately because every index that covers a
// record field is partial on one status; a single status IN (...) predicate
// matches none of them and scans the table.
const uploadCapacityCountSQL = `select
	(select count(*) from pgbase_meta.record_files where ((collection_id=$1 and record_id=$2) or (auth_collection_id=$1 and auth_user_id=$2)) and field_name=$3 and status='ready')
	+ (select count(*) from pgbase_meta.record_files where ((collection_id=$1 and record_id=$2) or (auth_collection_id=$1 and auth_user_id=$2)) and field_name=$3 and status='pending')`

func mimeAllowed(value string, allowed []string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, candidate := range allowed {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == value || strings.HasSuffix(candidate, "/*") && strings.HasPrefix(value, strings.TrimSuffix(candidate, "*")) {
			return true
		}
	}
	return false
}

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
	var file File
	// The authorization reads change no data; their FOR SHARE locks must not
	// wait for a WAL flush at commit. A snapshot conflict on a locked row is a
	// serialization failure, retried as a whole.
	err := database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), func(tx pgx.Tx) error {
			if err := scanFile(tx.QueryRow(ctx, `SELECT id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at
				FROM pgbase_meta.record_files WHERE id=$1 AND status='ready'`, id), &file); err != nil {
				return err
			}
			if err := s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead); err != nil {
				return err
			}
			policy, err := s.resolvedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
			if err != nil {
				return err
			}
			if *policy.Protected && token == "" {
				return ErrDenied
			}
			if variant != Original && variant != Thumbnail {
				if !containsVariant(policy.Thumbs, string(variant)) {
					return ErrNotFound
				}
			}
			return nil
		})
	}, nil)
	if err != nil {
		return File{}, err
	}
	return file, nil
}

func (s *Service) OpenRange(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant, token string, requested ByteRange) (File, RangeRead, error) {
	file, err := s.authorizeOpen(ctx, principal, id, variant, token)
	if err != nil {
		return File{}, RangeRead{}, err
	}
	return s.openAuthorizedRange(ctx, file, principal, variant, requested)
}

func (s *Service) openAuthorizedRange(ctx context.Context, file File, principal identity.Subject, variant Variant, requested ByteRange) (File, RangeRead, error) {
	key := file.ObjectKey
	var err error
	if variant == Thumbnail {
		key = file.ThumbnailKey
		if key == "" {
			return File{}, RangeRead{}, ErrNotFound
		}
	}
	if variant != Original && variant != Thumbnail {
		err = s.options.Hooks.Run(ctx, &lifecycle.Event{Kind: "file.transform", Data: publicFileAccessEvent(file, principal, variant)}, func() error { key, err = s.variantObject(ctx, file, string(variant)); return err })
		if err != nil {
			return File{}, RangeRead{}, err
		}
	}
	store, ok := s.objects.(ObjectRangeStore)
	if !ok {
		return File{}, RangeRead{}, ErrInvalid
	}
	finish, err := s.options.Hooks.Begin(ctx, &lifecycle.Event{Kind: "file.download", Data: publicFileAccessEvent(file, principal, variant)})
	if err != nil {
		finish(err)
		return File{}, RangeRead{}, err
	}
	result, err := store.OpenRange(ctx, key, requested)
	if err != nil {
		finish(err)
		return File{}, result, err
	}
	if variant != Original {
		prefix, prefixErr := store.OpenRange(ctx, key, ByteRange{Start: 0, End: 511})
		if prefixErr != nil {
			_ = result.Body.Close()
			finish(prefixErr)
			return File{}, RangeRead{}, prefixErr
		}
		result.Prefix, prefixErr = io.ReadAll(prefix.Body)
		_ = prefix.Body.Close()
		if prefixErr != nil {
			_ = result.Body.Close()
			finish(prefixErr)
			return File{}, RangeRead{}, prefixErr
		}
	}
	result.Body = newLifecycleReadCloser(ctx, result.Body, finish)
	return file, result, nil
}

func (s *Service) openAuthorizedObject(ctx context.Context, file File, principal identity.Subject, variant Variant) (File, io.ReadCloser, error) {
	key := file.ObjectKey
	var err error
	if variant == Thumbnail {
		key = file.ThumbnailKey
		if key == "" {
			return File{}, nil, ErrNotFound
		}
	}
	if variant != Original && variant != Thumbnail {
		err = s.options.Hooks.Run(ctx, &lifecycle.Event{Kind: "file.transform", Data: publicFileAccessEvent(file, principal, variant)}, func() error {
			key, err = s.variantObject(ctx, file, string(variant))
			return err
		})
		if err != nil {
			return File{}, nil, err
		}
	}
	finish, err := s.options.Hooks.Begin(ctx, &lifecycle.Event{Kind: "file.download", Data: publicFileAccessEvent(file, principal, variant)})
	if err != nil {
		finish(err)
		return File{}, nil, err
	}
	reader, err := s.objects.Open(ctx, key)
	if err != nil {
		finish(err)
		return File{}, nil, err
	}
	return file, newLifecycleReadCloser(ctx, reader, finish), nil
}

func (s *Service) Delete(ctx context.Context, principal identity.Subject, id uuid.UUID) error {
	if !principal.Valid() || id == uuid.Nil {
		return ErrInvalid
	}
	var preview File
	// The preview only reads; the delete below re-reads and re-authorizes under
	// FOR UPDATE, so a snapshot here is enough and needs no WAL flush wait.
	if err := database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), func(tx pgx.Tx) error {
			if err := scanFile(tx.QueryRow(ctx, `select id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at from pgbase_meta.record_files where id=$1 and status='ready'`, id), &preview); err != nil {
				return err
			}
			return s.authorizeField(ctx, tx, principal, preview.CollectionID, preview.RecordID, preview.Field, OperationWrite)
		})
	}, nil); err != nil {
		return err
	}
	event := &lifecycle.Event{Kind: "file.delete", Data: &FileEvent{File: preview, Principal: principal}}
	return s.options.Hooks.Run(ctx, event, func() error {
		return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, preview.CollectionID.String()+"/"+preview.RecordID.String()+"/"+preview.Field); err != nil {
				return err
			}
			var file File
			if err := scanFile(tx.QueryRow(ctx, `SELECT id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at
			FROM pgbase_meta.record_files WHERE id=$1 AND status='ready' FOR UPDATE`, id), &file); err != nil {
				return err
			}
			event.Data.(*FileEvent).File = file
			if err := s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite); err != nil {
				return err
			}
			policy, err := s.resolvedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite)
			if err != nil {
				return err
			}
			if policy.Required {
				var count int
				if err := tx.QueryRow(ctx, `select count(*) from pgbase_meta.record_files where ((collection_id=$1 and record_id=$2) or (auth_collection_id=$1 and auth_user_id=$2)) and field_name=$3 and status='ready'`, file.CollectionID, file.RecordID, file.Field).Scan(&count); err != nil {
					return err
				}
				if count <= 1 {
					return ErrRequired
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE pgbase_meta.record_files SET status='deleted',deleted_at=CURRENT_TIMESTAMP WHERE id=$1`, id); err != nil {
				return err
			}
			return enqueueFileObjects(ctx, tx, file)
		})
	})
}

func (s *Service) List(ctx context.Context, principal identity.Subject, collectionID, recordID uuid.UUID, field string) ([]File, error) {
	if !principal.Valid() || collectionID == uuid.Nil || recordID == uuid.Nil || !fieldPattern.MatchString(field) {
		return nil, ErrInvalid
	}
	var files []File
	// Read-only, like authorizeOpen: a snapshot avoids a WAL flush wait for the
	// FOR SHARE locks. Each retried attempt starts from an empty result.
	err := database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), func(tx pgx.Tx) error {
			files = make([]File, 0)
			if err := s.authorizeField(ctx, tx, principal, collectionID, recordID, field, OperationRead); err != nil {
				return err
			}
			policy, err := s.resolvedPolicy(ctx, tx, principal, collectionID, recordID, field, OperationRead)
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at
				FROM pgbase_meta.record_files WHERE ((collection_id=$1 AND record_id=$2) OR (auth_collection_id=$1 AND auth_user_id=$2)) AND field_name=$3 AND status='ready' ORDER BY created_at,id`, collectionID, recordID, field)

			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var file File
				if err := scanFile(rows, &file); err != nil {
					return err
				}
				file.Public = !*policy.Protected && !policy.Hidden
				files = append(files, file)
			}
			return rows.Err()
		})
	}, nil)
	return files, err
}

func (s *Service) MintDownloadToken(ctx context.Context, principal identity.Subject, id uuid.UUID, variant Variant) (string, error) {
	if !principal.Valid() || id == uuid.Nil || !validVariant(variant) {
		return "", ErrInvalid
	}
	var file File
	// Read-only, like authorizeOpen: no WAL flush wait for the FOR SHARE locks.
	if err := database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), func(tx pgx.Tx) error {
			if err := scanFile(tx.QueryRow(ctx, `SELECT id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at
				FROM pgbase_meta.record_files WHERE id=$1 AND status='ready'`, id), &file); err != nil {
				return err
			}
			if variant == Thumbnail && file.ThumbnailKey == "" {
				return ErrNotFound
			}
			if variant != Original && variant != Thumbnail {
				policy, err := s.resolvedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
				if err != nil {
					return err
				}
				if !containsVariant(policy.Thumbs, string(variant)) {
					return ErrNotFound
				}
			}
			return s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationRead)
		})
	}, nil); err != nil {
		return "", err
	}
	var token string
	err := s.options.Hooks.Run(ctx, &lifecycle.Event{Kind: "file.token", Data: publicFileAccessEvent(file, principal, variant)}, func() error {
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

func scanFile(row pgx.Row, file *File) error {
	var hash []byte
	if err := row.Scan(&file.ID, &file.CollectionID, &file.RecordID, &file.OwnerID, &file.Field, &file.Filename, &file.ContentType, &file.Size, &hash, &file.ObjectKey, &file.ThumbnailKey, &file.CreatedAt, &file.ReadyAt); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if len(hash) != sha256.Size {
		return ErrInvalid
	}
	copy(file.SHA256[:], hash)
	return nil
}

func validFilename(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return false
	}
	for _, character := range name {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableUUID(value uuid.UUID) any {
	if value == uuid.Nil {
		return nil
	}
	return value
}

type countingReader struct {
	reader  io.Reader
	maximum int64
	count   int64
	err     error
	eof     bool
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	if r.count >= r.maximum+1 {
		r.err = ErrTooLarge
		return 0, r.err
	}
	remaining := r.maximum + 1 - r.count
	if int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	n, err := r.reader.Read(buffer)
	r.count += int64(n)
	if errors.Is(err, io.EOF) {
		r.eof = true
	}
	if r.count > r.maximum {
		r.err = ErrTooLarge
		return n, r.err
	}
	return n, err
}
