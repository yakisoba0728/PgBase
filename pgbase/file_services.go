package pgbase

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/accessrule"
	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

type requiredFileValidator struct{ schemas *schema.Service }

func (v requiredFileValidator) ValidateRecords(ctx context.Context, tx pgx.Tx, request recordops.BatchRequest, results []recordops.MutationResult) error {
	catalog, err := v.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return err
	}
	type recordKey struct{ collection, record uuid.UUID }
	checked := make(map[recordKey]bool)
	// Only inspect collections touched by this batch, once per collection.
	required := make(map[uuid.UUID]bool)
	for index, result := range results {
		if result.Record == nil || index >= len(request.Operations) {
			continue
		}
		operation := request.Operations[index]
		collectionName := operation.CollectionName()
		if operation.Delete != nil || collectionName == "" {
			continue
		}
		collection, ok := catalog.Collections[collectionName]
		rawID, idOK := result.Record.Data["id"].(string)
		recordID, parseErr := uuid.Parse(rawID)
		if !ok || !idOK || parseErr != nil {
			return schema.ErrConflict
		}
		if _, seen := required[collection.ID]; !seen {
			required[collection.ID] = slices.ContainsFunc(collection.Fields, func(field schema.Field) bool {
				return field.Type == schema.TypeFile && field.Required
			})
		}
		if !required[collection.ID] {
			continue
		}
		key := recordKey{collection.ID, recordID}
		if checked[key] {
			continue
		}
		checked[key] = true
		var missing string
		err = tx.QueryRow(ctx, `select coalesce((select f.name from pgbase_meta.fields f
			where f.collection_id=$1 and f.field_type='file' and f.required
			and exists(select 1 from pgbase_meta.record_revisions r where r.collection_id=$1 and r.record_id=$2)
			and not exists(select 1 from pgbase_meta.record_files rf where rf.collection_id=$1 and rf.record_id=$2 and rf.field_name=f.name and rf.status='ready')
			order by f.ordinal limit 1),'')`, collection.ID, recordID).Scan(&missing)
		if err != nil {
			return err
		}
		if missing != "" {
			return &query.ValidationError{Details: []query.ValidationDetail{{Field: missing, Code: "required_file"}}}
		}
	}
	return nil
}

func (app *App) configureFiles(ctx context.Context, dependencies *api.Dependencies, schemas *schema.Service) (*filestore.Service, filestore.ObjectStore, error) {
	options := app.options
	files := options.Files
	if files.Driver == "" {
		return nil, nil, nil
	}
	objects, err := filestore.NewStorageController(ctx, app.pool, options.TokenSecret, filestore.StorageConfig{
		Driver: files.Driver, LocalDirectory: files.LocalDirectory,
		Bucket: files.S3Bucket, Region: files.S3Region, Endpoint: files.S3Endpoint,
		AccessKey: files.S3AccessKey, SecretKey: files.S3SecretKey, UsePathStyle: files.S3UsePathStyle,
		AllowInsecureLoopback: files.S3AllowInsecureLoopback,
	})
	if err != nil {
		return nil, nil, err
	}
	objects.SetRecorder(app.recorder)
	dependencies.StorageAdministration = objects
	if options.Hooks != nil {
		dependencies.StorageAdministration = hookedStorageAdministration{service: objects, registry: options.Hooks}
	}
	migrations := filestore.NewObjectMigrationService(objects, files.MigrationScratchDirectory)
	dependencies.StorageMigrations = migrations
	catalog := fileCatalog{schemas: schemas, allowedTypes: files.AllowedTypes}
	service, err := filestore.NewService(app.pool, objects, catalog.authorize, filestore.Options{
		MaximumBytes:       files.MaximumBytes,
		MaximumImagePixels: files.MaximumImagePixels,
		ThumbnailDimension: files.ThumbnailDimension,
		AllowedTypes:       files.AllowedTypes,
		TokenSecret:        options.TokenSecret,
		TokenTTL:           files.DownloadTokenTTL,
		Policy:             catalog.policy,
		MetadataCatalog:    catalog.collection,
		Hooks:              options.Hooks,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("configure file service: %w", err)
	}
	dependencies.Files = service
	app.fileWorker = service
	app.storageMigrationWorker = migrations
	return service, objects, nil
}

// File access, policy and metadata must all use the transaction's pinned schema.
type fileCatalog struct {
	schemas      *schema.Service
	allowedTypes []string
}

func (f fileCatalog) collection(ctx context.Context, tx pgx.Tx, id uuid.UUID) (schema.Collection, error) {
	catalog, err := f.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return schema.Collection{}, err
	}
	collection, ok := catalog.CollectionByID(id)
	if !ok {
		return schema.Collection{}, filestore.ErrNotFound
	}
	return collection, nil
}

func (f fileCatalog) policy(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string) (filestore.FieldPolicy, error) {
	collection, err := f.collection(ctx, tx, id)
	if err != nil {
		return filestore.FieldPolicy{}, err
	}
	for _, field := range collection.Fields {
		if field.Name == name && field.Type == schema.TypeFile {
			return f.fieldPolicy(field), nil
		}
	}
	return filestore.FieldPolicy{}, filestore.ErrNotFound
}

func (f fileCatalog) fieldPolicy(field schema.Field) filestore.FieldPolicy {
	options := field.Options
	protected := options.Protected == nil || *options.Protected
	allowed := options.MimeTypes
	if len(allowed) == 0 {
		allowed = f.allowedTypes
	}
	policy := filestore.FieldPolicy{
		MaximumBytes: 5 << 20, MaximumCount: 1,
		MimeTypes: slices.Clone(allowed), Thumbs: slices.Clone(options.Thumbs),
		Required: field.Required, Hidden: field.Hidden, Protected: &protected,
	}
	if options.MaxFileSize != nil {
		policy.MaximumBytes = *options.MaxFileSize
	}
	if options.MaxSelect != nil {
		policy.MaximumCount = *options.MaxSelect
	}
	return policy
}

func (f fileCatalog) authorize(ctx context.Context, tx pgx.Tx, principal identity.Subject, collectionID, recordID uuid.UUID, field string, operation filestore.Operation) error {
	catalog, err := f.schemas.EnsureCurrent(ctx, tx)
	if err != nil {
		return err
	}
	collection, ok := catalog.CollectionByID(collectionID)
	if !ok {
		return filestore.ErrNotFound
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM pgbase_meta.collections c
			JOIN pgbase_meta.fields f ON f.collection_id=c.id
			JOIN pgbase_meta.record_revisions r ON r.collection_id=c.id
			WHERE c.id=$1 AND r.record_id=$2 AND f.name=$3 AND f.field_type='file')`, collectionID, recordID, field).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return filestore.ErrNotFound
	}
	if principal.Kind == identity.Administrator {
		return nil
	}
	if principal.Kind != identity.User {
		return filestore.ErrDenied
	}
	if err := recordaccess.AuthorizeUser(ctx, tx, collectionID, principal.ID); err != nil {
		if err == recordaccess.ErrDenied || err == recordaccess.ErrUnsupported {
			return filestore.ErrDenied
		}
		return err
	}
	action := "view"
	if operation == filestore.OperationWrite {
		action = "update"
	}
	allowed, err := recordaccess.AllowsRecordInCatalog(ctx, tx, catalog, collection, principal, action, recordID, false, accessrule.RequestContextFromContext(ctx))
	if err != nil {
		return err
	}
	if !allowed {
		return filestore.ErrNotFound
	}
	return nil
}
