package filestore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
)

var errStagedRollback = errors.New("staged upload rolled back")

// StagedFile is an immutable handle to bytes uploaded before a record
// transaction. Its fields are intentionally private so callers cannot swap an
// object key, digest, or declared metadata between Stage and Commit.
type StagedFile struct {
	file         File
	storageLease storageLease
	ownership    *stagedObjectOwnership
	completion   *stagedCompletion
}

type stagedCompletion struct {
	once    sync.Once
	finish  func(error)
	release func()
}

type stagedObjectOwnership struct {
	conn    *pgx.Conn
	key     string
	ownConn bool
	once    sync.Once
}

func (o *stagedObjectOwnership) release() {
	if o == nil {
		return
	}
	o.once.Do(func() {
		if o.ownConn {
			_ = database.CloseCoordinationSession(context.Background(), o.conn)
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = o.conn.Exec(cleanup, `select pg_advisory_unlock(hashtextextended($1,0))`, stagedObjectLockName(o.key))
	})
}

func (s StagedFile) ID() uuid.UUID       { return s.file.ID }
func (s StagedFile) Filename() string    { return s.file.Filename }
func (s StagedFile) ContentType() string { return s.file.ContentType }
func (s StagedFile) Size() int64         { return s.file.Size }
func (s StagedFile) SHA256() [32]byte    { return s.file.SHA256 }

type AttachmentChange struct {
	CollectionID uuid.UUID
	RecordID     uuid.UUID
	Field        string
	Additions    []StagedFile
	DeleteIDs    []uuid.UUID
}

// Stage durably writes and validates bytes without assuming that the owning
// record exists yet. Call Commit in the record transaction or Cleanup on every
// failure path.
func (s *Service) Stage(ctx context.Context, principal identity.Subject, input Upload) (StagedFile, error) {
	ctx, release, err := s.beginStorageOperation(ctx)
	if err != nil {
		return StagedFile{}, err
	}
	event := &lifecycle.Event{Kind: "file.upload", Data: &FileEvent{File: input.metadata(), Principal: principal, Staged: true}}
	finish, err := s.options.Hooks.Begin(ctx, event)
	// The handle takes ownership only after the object and event are ready.
	// Until then, a rejected hook, failed write or panic must release admission.
	var staged StagedFile
	transferred := false
	defer func() {
		if transferred {
			return
		}
		staged.ownership.release()
		release()
		if err == nil {
			err = errStagedRollback
		}
		finish(err)
	}()
	if err != nil {
		return StagedFile{}, err
	}
	staged, err = s.stage(ctx, principal, input)
	if err != nil {
		return StagedFile{}, err
	}
	event.Data.(*FileEvent).File = staged.file
	staged.completion = &stagedCompletion{finish: finish, release: release}
	staged.storageLease, _ = ctx.Value(storageLeaseContextKey{}).(storageLease)
	transferred = true
	return staged, nil
}

func (s *Service) stage(ctx context.Context, principal identity.Subject, input Upload) (StagedFile, error) {
	if !principal.Valid() {
		return StagedFile{}, ErrInvalid
	}
	file, err := s.prepareUpload(input)
	if err != nil {
		// Staging reports invalid metadata uniformly, including oversize declarations.
		return StagedFile{}, ErrInvalid
	}
	file.OwnerID = principal.ID
	ownership, err := s.reserveStagedObject(ctx, file.ObjectKey)
	if err != nil {
		return StagedFile{}, err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			ownership.release()
		}
	}()
	if err := s.writeVerifiedUpload(ctx, file, input.Body); err != nil {
		return StagedFile{}, err
	}
	succeeded = true
	return StagedFile{file: file, ownership: ownership}, nil
}

func (s *Service) reserveStagedObject(ctx context.Context, key string) (*stagedObjectOwnership, error) {
	return s.reserveObject(ctx, key, false)
}

func (s *Service) reserveObject(ctx context.Context, key string, retain bool) (*stagedObjectOwnership, error) {
	lease, _ := ctx.Value(storageLeaseContextKey{}).(storageLease)
	conn, ownConn := lease.conn, false
	var err error
	if conn == nil {
		conn, err = s.pool.OpenCoordinationSession(ctx)
		if err != nil {
			return nil, err
		}
		ownConn = true
	}
	ownership := &stagedObjectOwnership{conn: conn, key: key, ownConn: ownConn}
	if _, err = conn.Exec(ctx, `select pg_advisory_lock(hashtextextended($1,0))`, stagedObjectLockName(key)); err != nil {
		ownership.release()
		return nil, err
	}
	if _, err = s.pool.Exec(ctx, `insert into pgbase_meta.file_object_deletions(object_key,queued_at,retain_on_success) values($1,CURRENT_TIMESTAMP,$2) on conflict(object_key) do nothing`, key, retain); err != nil {
		ownership.release()
		return nil, err
	}
	return ownership, nil
}

func stagedObjectLockName(key string) string { return "file-staged-object/" + key }

// Commit attaches staged objects in the caller's transaction. Repeating the
// exact same staged handles is safe: after a committed attempt it returns the
// already-ready rows, and after a rolled-back attempt (for example a retried
// serialization failure) it attaches them again. Commit keeps each handle's
// staging lock; CompleteStaged or Cleanup releases it once the outcome of the
// caller's transaction is known.
func (s *Service) Commit(ctx context.Context, tx pgx.Tx, principal identity.Subject, changes []AttachmentChange) ([]File, error) {
	if tx == nil || !principal.Valid() {
		return nil, ErrInvalid
	}
	if err := s.guardStagedPublication(ctx, tx, changes); err != nil {
		return nil, err
	}
	result := make([]File, 0)
	for _, change := range changes {
		if change.CollectionID == uuid.Nil || change.RecordID == uuid.Nil || !fieldPattern.MatchString(change.Field) {
			return nil, ErrInvalid
		}
		if err := s.authorizeField(ctx, tx, principal, change.CollectionID, change.RecordID, change.Field, OperationWrite); err != nil {
			return nil, err
		}
		policy, err := s.policy(ctx, tx, change.CollectionID, change.Field)
		if err != nil {
			return nil, err
		}
		if err := lockFileField(ctx, tx, change.CollectionID, change.RecordID, change.Field); err != nil {
			return nil, err
		}
		if err := change.removeFiles(ctx, tx); err != nil {
			return nil, err
		}
		if err := change.checkCapacity(ctx, tx, policy); err != nil {
			return nil, err
		}
		for _, staged := range change.Additions {
			file, err := s.attachStaged(ctx, tx, principal, change, policy, staged)
			if err != nil {
				return nil, err
			}
			result = append(result, file)
		}
	}
	return result, nil
}

// All additions must belong to the same storage revision. A deletion-only
// transaction has no newly written object to guard.
func (s *Service) guardStagedPublication(ctx context.Context, tx pgx.Tx, changes []AttachmentChange) error {
	publicationCtx := ctx
	hasAddition := false
	for _, change := range changes {
		for _, staged := range change.Additions {
			hasAddition = true
			if staged.storageLease.store == nil {
				continue
			}
			if existing, ok := publicationCtx.Value(storageLeaseContextKey{}).(storageLease); ok && existing.revision != staged.storageLease.revision {
				return ErrStorageConflict
			}
			publicationCtx = context.WithValue(publicationCtx, storageLeaseContextKey{}, staged.storageLease)
		}
	}
	if !hasAddition {
		return nil
	}
	return s.guardStoragePublication(publicationCtx, tx)
}

// Repeating a committed deletion is safe only for the same record and field.
func (change AttachmentChange) removeFiles(ctx context.Context, tx pgx.Tx) error {
	for _, id := range change.DeleteIDs {
		var object, thumbnail string
		err := tx.QueryRow(ctx, `update pgbase_meta.record_files set status='deleted',deleted_at=current_timestamp where id=$1 and collection_id=$2 and record_id=$3 and field_name=$4 and status='ready' returning object_key,coalesce(thumbnail_object_key,'')`, id, change.CollectionID, change.RecordID, change.Field).Scan(&object, &thumbnail)
		if errors.Is(err, pgx.ErrNoRows) {
			var status string
			if lookupErr := tx.QueryRow(ctx, `select status from pgbase_meta.record_files where id=$1 and collection_id=$2 and record_id=$3 and field_name=$4`, id, change.CollectionID, change.RecordID, change.Field).Scan(&status); lookupErr != nil || status != "deleted" {
				return ErrNotFound
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := enqueueFileObjects(ctx, tx, File{ID: id, ObjectKey: object, ThumbnailKey: thumbnail}); err != nil {
			return err
		}
	}
	return nil
}

// Check every staged reference before inserting any rows. A replay of a
// committed handle already contributes to the ready count.
func (change AttachmentChange) checkCapacity(ctx context.Context, tx pgx.Tx, policy FieldPolicy) error {
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from pgbase_meta.record_files where collection_id=$1 and record_id=$2 and field_name=$3 and status='ready'`, change.CollectionID, change.RecordID, change.Field).Scan(&count); err != nil {
		return err
	}
	newCount := 0
	for _, staged := range change.Additions {
		if err := lockObjectReference(ctx, tx, staged.file.ObjectKey); err != nil {
			return err
		}
		var object, status string
		err := tx.QueryRow(ctx, `select object_key,status from pgbase_meta.record_files where id=$1`, staged.file.ID).Scan(&object, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			// The reference lock blocks GC for the rest of this transaction.
			// The staging lock stays held until CompleteStaged, so a rollback
			// leaves the object fenced from GC and a retry still owns it.
			if staged.ownership == nil {
				return ErrStorageConflict
			}
			var owned bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and pid=$1 and database=(select oid from pg_database where datname=current_database()) and classid=((hashtextextended($2,0) >> 32) & 4294967295)::oid and objid=(hashtextextended($2,0) & 4294967295)::oid and objsubid=1 and mode='ExclusiveLock' and granted)`, int32(staged.ownership.conn.PgConn().PID()), stagedObjectLockName(staged.file.ObjectKey)).Scan(&owned); err != nil {
				return err
			}
			if !owned {
				return ErrStorageConflict
			}
			newCount++
			continue
		}
		if err != nil || object != staged.file.ObjectKey || status != "ready" {
			return ErrInvalid
		}
	}
	if count+newCount > policy.MaximumCount {
		return ErrTooMany
	}
	if policy.Required && count+newCount == 0 {
		return ErrRequired
	}
	return nil
}

func (s *Service) attachStaged(ctx context.Context, tx pgx.Tx, principal identity.Subject, change AttachmentChange, policy FieldPolicy, staged StagedFile) (File, error) {
	file := staged.file
	if file.ID == uuid.Nil || file.ObjectKey == "" {
		return File{}, ErrTooLarge
	}
	if err := policy.validateFile(file); err != nil {
		return File{}, err
	}
	file.CollectionID, file.RecordID, file.Field, file.ReadyAt = change.CollectionID, change.RecordID, change.Field, s.options.Now().UTC()
	if principal.Kind != identity.User {
		file.OwnerID = uuid.Nil
	}
	tag, err := tx.Exec(ctx, `insert into pgbase_meta.record_files(id,collection_id,record_id,owner_id,field_name,filename,content_type,size_bytes,sha256,object_key,status,created_at,ready_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'ready',$11,$12) on conflict(id) do nothing`, file.ID, file.CollectionID, file.RecordID, nullableUUID(file.OwnerID), file.Field, file.Filename, file.ContentType, file.Size, file.SHA256[:], file.ObjectKey, file.CreatedAt, file.ReadyAt)
	if err != nil {
		return File{}, err
	}
	if tag.RowsAffected() == 0 {
		existing, err := readReadyFile(ctx, tx, file.ID, false)
		if err != nil {
			return File{}, err
		}
		if existing.ObjectKey != file.ObjectKey || existing.CollectionID != file.CollectionID || existing.RecordID != file.RecordID || existing.Field != file.Field {
			return File{}, ErrInvalid
		}
		file = existing
	}
	if _, err := tx.Exec(ctx, `delete from pgbase_meta.file_object_deletions where object_key=$1`, file.ObjectKey); err != nil {
		return File{}, err
	}

	return file, nil
}

// Cleanup only queues objects that have no metadata reference. The worker
// performs physical deletion behind the backup/GC gate.
func (s *Service) Cleanup(ctx context.Context, staged []StagedFile) error {
	var cleanupErr error
	for _, item := range staged {
		if err := s.queueUnreferenced(ctx, item.file.ObjectKey); err != nil {
			cleanupErr = err
			break
		}
	}
	if cleanupErr == nil {
		cleanupErr = errStagedRollback
	}
	s.CompleteStaged(staged, cleanupErr)
	if errors.Is(cleanupErr, errStagedRollback) {
		return nil
	}
	return cleanupErr
}

// CompleteStaged transfers the owner's final outcome once across all copies of
// a staged handle, then releases its object and storage admission leases.
func (s *Service) CompleteStaged(staged []StagedFile, operationErr error) {
	for _, item := range staged {
		if item.completion == nil {
			item.ownership.release()
			continue
		}
		item.completion.once.Do(func() {
			defer item.completion.release()
			defer item.ownership.release()
			item.completion.finish(operationErr)
		})
	}
}

func (s *Service) queueUnreferenced(ctx context.Context, key string) error {
	return s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockObjectReference(ctx, tx, key); err != nil {
			return err
		}
		var referenced bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from pgbase_meta.record_files where object_key=$1)`, key).Scan(&referenced); err != nil {
			return err
		}
		if referenced {
			return nil
		}
		return enqueueObjects(ctx, tx, key)
	})
}

func lockObjectReference(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, "file-object/"+key)
	return err
}
