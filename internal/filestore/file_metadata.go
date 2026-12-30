package filestore

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

// Keep columns in the order expected by scanFile for both owner types.
const selectFile = `SELECT id,coalesce(collection_id,auth_collection_id),coalesce(record_id,auth_user_id),
    coalesce(owner_id,'00000000-0000-0000-0000-000000000000'),field_name,filename,content_type,
    size_bytes,sha256,object_key,coalesce(thumbnail_object_key,''),created_at,ready_at
    FROM pgbase_meta.record_files`
const selectReadyFile = selectFile + ` WHERE id=$1 AND status='ready'`

func readReadyFile(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (File, error) {
	statement := selectReadyFile
	if forUpdate {
		statement += " FOR UPDATE"
	}
	var file File
	err := scanFile(tx.QueryRow(ctx, statement, id), &file)
	return file, err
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

// Metadata and access decisions must share a snapshot. Retry both if a
// FOR SHARE lock conflicts with a concurrent change.
func (s *Service) checkedReadyFile(ctx context.Context, id uuid.UUID, check func(pgx.Tx, File) error) (File, error) {
	var file File
	err := database.Retry(ctx, func() error {
		return s.pool.InTx(ctx, database.ReadSnapshotOptions(), func(tx pgx.Tx) error {
			candidate, err := readReadyFile(ctx, tx, id, false)
			if err != nil {
				return err
			}
			if err := check(tx, candidate); err != nil {
				return err
			}
			file = candidate
			return nil
		})
	}, nil)
	if err != nil {
		return File{}, err
	}
	return file, nil
}

// Direct uploads, staged changes and deletions serialize the membership of
// the same record field before checking capacity or deleting its last file.
func lockFileField(ctx context.Context, tx pgx.Tx, collectionID, recordID uuid.UUID, field string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, collectionID.String()+"/"+recordID.String()+"/"+field)
	return err
}
