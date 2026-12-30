package filestore

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
)

// Staged uploads have no record binding until the owning transaction commits.
func (input Upload) metadata() File {
	return File{Filename: input.Filename, ContentType: input.ContentType, Size: input.Size, SHA256: input.SHA256}
}

func (s *Service) prepareUpload(input Upload) (File, error) {
	if !validFilename(input.Filename) || input.Body == nil || input.Size < 0 {
		return File{}, ErrInvalid
	}
	if input.Size > s.options.MaximumBytes {
		return File{}, ErrTooLarge
	}
	if _, ok := s.allowed[input.ContentType]; !ok {
		return File{}, ErrInvalid
	}
	file := input.metadata()
	file.CreatedAt = s.options.Now().UTC()
	file.ID = uuid.New()
	file.ObjectKey = "objects/" + uuid.NewString()
	return file, nil
}

func (s *Service) Upload(ctx context.Context, principal identity.Subject, input Upload) (File, error) {
	ctx, release, err := s.beginStorageOperation(ctx)
	if err != nil {
		return File{}, err
	}
	defer release()
	metadata := input.metadata()
	metadata.CollectionID, metadata.RecordID, metadata.Field = input.CollectionID, input.RecordID, input.Field
	event := &lifecycle.Event{Kind: "file.upload", Data: &FileEvent{File: metadata, Principal: principal}}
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
	if !principal.Valid() || input.CollectionID == uuid.Nil || input.RecordID == uuid.Nil || !fieldPattern.MatchString(input.Field) {
		return File{}, ErrInvalid
	}
	file, err := s.prepareUpload(input)
	if err != nil {
		return File{}, err
	}
	file.CollectionID, file.RecordID, file.Field = input.CollectionID, input.RecordID, input.Field
	if principal.Kind == identity.User {
		file.OwnerID = principal.ID
	}
	if err := s.reserveUpload(ctx, principal, file); err != nil {
		return File{}, err
	}

	// Once pending, all failures share one cleanup path. The closure sees
	// the thumbnail key even if its metadata or object write failed.
	ready := false
	defer func() {
		if !ready {
			s.failUpload(context.WithoutCancel(ctx), file)
		}
	}()
	if err := s.storeUpload(ctx, &file, input.Body); err != nil {
		return File{}, err
	}
	file.ReadyAt = s.options.Now().UTC()
	if err := s.publishUpload(ctx, principal, file); err != nil {
		return File{}, err
	}
	ready = true
	return file, nil
}

func (s *Service) reserveUpload(ctx context.Context, principal identity.Subject, file File) error {
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		policy, err := s.authorizedPolicy(ctx, tx, principal, file.CollectionID, file.RecordID, file.Field, OperationWrite)
		if err != nil {
			return err
		}
		if err := policy.validateFile(file); err != nil {
			return err
		}
		// Serialize membership changes for this record field so concurrent
		// uploads cannot both observe capacity and exceed MaximumCount.
		if err := lockFileField(ctx, tx, file.CollectionID, file.RecordID, file.Field); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, uploadCapacityCountSQL, file.CollectionID, file.RecordID, file.Field).Scan(&count); err != nil {
			return err
		}
		if count >= policy.MaximumCount {
			return ErrTooMany
		}
		var auth bool
		if e := tx.QueryRow(ctx, `select exists(select 1 from pgbase_meta.auth_collections where id=$1)`, file.CollectionID).Scan(&auth); e != nil {
			return e
		}
		ownerColumns := "collection_id,record_id"
		if auth {
			ownerColumns = "auth_collection_id,auth_user_id"
		}
		_, err = tx.Exec(ctx, `INSERT INTO pgbase_meta.record_files
            (id,`+ownerColumns+`,owner_id,field_name,filename,content_type,size_bytes,sha256,object_key,status,created_at)
            VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',$11)`,
			file.ID, file.CollectionID, file.RecordID, nullableUUID(file.OwnerID), file.Field, file.Filename, file.ContentType, file.Size, file.SHA256[:], file.ObjectKey, file.CreatedAt)
		return err
	})
}

func (s *Service) storeUpload(ctx context.Context, file *File, body io.Reader) error {
	if err := s.writeVerifiedUpload(ctx, *file, body); err != nil {
		return err
	}
	thumbnail, err := s.buildThumbnail(ctx, *file)
	if err != nil || len(thumbnail) == 0 {
		return err
	}
	// Persist the thumbnail intent before writing the object. A sweeper can
	// still find it if the process stops before the ready transaction.
	file.ThumbnailKey = "thumbnails/" + uuid.NewString()
	tag, err := s.pool.Exec(ctx, `UPDATE pgbase_meta.record_files SET thumbnail_object_key=$2 WHERE id=$1 AND status='pending'`, file.ID, file.ThumbnailKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return putObject(ctx, s.objects, file.ThumbnailKey, bytes.NewReader(thumbnail), int64(len(thumbnail)))
}

func (s *Service) publishUpload(ctx context.Context, principal identity.Subject, file File) error {
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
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
}

func (policy FieldPolicy) validateFile(file File) error {
	if file.Size > policy.MaximumBytes {
		return ErrTooLarge
	}
	if !mimeAllowed(file.ContentType, policy.MimeTypes) {
		return ErrInvalid
	}
	return nil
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
