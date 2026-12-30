package filestore

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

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

func (s *Service) Delete(ctx context.Context, principal identity.Subject, id uuid.UUID) error {
	if !principal.Valid() || id == uuid.Nil {
		return ErrInvalid
	}
	// Recheck membership and authorization under FOR UPDATE after the hook.
	preview, err := s.checkedReadyFile(ctx, id, func(tx pgx.Tx, file File) error {
		return s.authorizeField(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite)
	})
	if err != nil {
		return err
	}
	event := &lifecycle.Event{Kind: "file.delete", Data: &FileEvent{File: preview, Principal: principal}}
	return s.options.Hooks.Run(ctx, event, func() error {
		return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if err := lockFileField(ctx, tx, preview.CollectionID, preview.RecordID, preview.Field); err != nil {
				return err
			}
			file, err := readReadyFile(ctx, tx, id, true)
			if err != nil {
				return err
			}
			event.Data.(*FileEvent).File = file
			policy, err := s.authorizedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite)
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
			policy, err := s.authorizedPolicy(ctx, tx, principal, collectionID, recordID, field, OperationRead)
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, selectFile+` WHERE ((collection_id=$1 AND record_id=$2) OR (auth_collection_id=$1 AND auth_user_id=$2)) AND field_name=$3 AND status='ready' ORDER BY created_at,id`, collectionID, recordID, field)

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
