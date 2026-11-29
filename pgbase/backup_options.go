package pgbase

import (
	"context"
	"errors"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/filestore"
)

// BackupOptions enables the web backup console in a private local directory.
// RunManaged supports restore activation while retaining the previous database.
// Embedders using New/Run may supply Activate to implement their own supervisor.
type BackupOptions struct {
	Directory  string
	S3         BackupS3Options
	Retention  int
	Activate   func(context.Context, RestoreTarget) error
	manager    *backup.Manager
	controller *backup.StorageController
	// finishRelay forwards RunManaged's backup jobs to the serving app's metrics.
	finishRelay *backupFinishRelay
}
type BackupS3Options struct {
	Bucket, Prefix, Region, Endpoint, AccessKey, SecretKey string
	UsePathStyle                                           bool
}
type RestoreTarget = backup.Target

// ErrActivationOutcomeUnknown tells custom activation code to retain a target
// when it cannot prove whether an external supervisor already activated it.
var ErrActivationOutcomeUnknown = backup.ErrActivationOutcomeUnknown

func withBackupServices(ctx context.Context, dependencies api.Dependencies, files *filestore.Service, pool *database.Pool, options Options) (api.Dependencies, *backup.Manager, error) {
	if options.Backups.manager != nil {
		dependencies.Backups = options.Backups.manager
		dependencies.BackupStorageAdministration = options.Backups.controller
		return dependencies, nil, nil
	}
	if err := validateBackupOptions(options.Backups); err != nil {
		return dependencies, nil, err
	}
	if options.Backups.Directory == "" {
		return dependencies, nil, nil
	}
	var objects backup.ObjectSource
	if files != nil {
		objects = files
	}
	localRepository := backup.NewLocalRepository(options.Backups.Directory)
	controller, err := backup.NewStorageController(ctx, pool, options.TokenSecret, localRepository, backup.StorageConfig{Driver: func() string {
		if options.Backups.S3.Bucket != "" {
			return "s3"
		}
		return "local"
	}(), Bucket: options.Backups.S3.Bucket, Prefix: options.Backups.S3.Prefix, Region: options.Backups.S3.Region, Endpoint: options.Backups.S3.Endpoint, AccessKey: options.Backups.S3.AccessKey, SecretKey: options.Backups.S3.SecretKey, UsePathStyle: options.Backups.S3.UsePathStyle, Retention: options.Backups.Retention})
	if err != nil {
		return dependencies, nil, err
	}
	dependencies.BackupStorageAdministration = controller
	warnPlaintextBackupEndpoint(ctx, controller, options)
	alerter := newBackupFailureAlerter(pool, options)
	manager, err := backup.NewManager(backup.ManagerOptions{
		Directory:  options.Backups.Directory,
		Repository: controller,
		Retention:  options.Backups.Retention,
		Lifecycle:  backupLifecycle(options.Hooks),
		LogError: func(ctx context.Context, err error) {
			options.Logger.ErrorContext(ctx, "backup operation failed", "error", err)
		},
		OnFailure: func(ctx context.Context, job backup.Job) {
			alerter.Notify(ctx, job)
		},
		OnFinish: func(ctx context.Context, job backup.Job) {
			recordBackupJob(ctx, optionalRecorder(dependencies.Metrics), job)
		},
		Create: func(ctx context.Context, destination string) error {
			return backup.CreateOnline(ctx, destination, options.DatabaseURL, objects)
		},
		Restore: func(ctx context.Context, directory string) error {
			if options.Backups.Activate == nil {
				return errors.New("restore activation requires RunManaged or BackupOptions.Activate")
			}
			target, err := backup.RestoreNew(ctx, directory, options.DatabaseURL, options.Backups.Directory+"/targets")
			if err != nil {
				return err
			}
			err = options.Backups.Activate(ctx, target)
			if err != nil && !errors.Is(err, ErrActivationOutcomeUnknown) {
				cleanup, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
				defer cancel()
				err = errors.Join(err, backup.DiscardTarget(cleanup, target))
			}
			return err
		},
	})
	if err != nil {
		return dependencies, nil, err
	}
	dependencies.Backups = manager
	return dependencies, manager, nil
}

func backupLifecycle(registry *HookRegistry) backup.Lifecycle {
	if registry == nil {
		return nil
	}
	return backupLifecycleHooks{registry}
}

func validateBackupOptions(options BackupOptions) error {
	configured := options.S3.Bucket != "" || options.S3.Prefix != "" || options.S3.Region != "" || options.S3.Endpoint != "" || options.S3.AccessKey != "" || options.S3.SecretKey != ""
	if configured && options.Directory == "" {
		return errors.New("backup directory is required for S3 backup receipts and scratch data")
	}
	if configured && (options.S3.Bucket == "" || options.S3.Region == "" || (options.S3.AccessKey == "") != (options.S3.SecretKey == "")) {
		return errors.New("backup S3 bucket, region, and paired credentials are required")
	}
	return nil
}

// plaintextEndpointWarning is logged when the active backup target sends S3
// credentials and archives over unencrypted HTTP to a host that is not
// loopback or a private IP literal. Plain http stays accepted so private
// MinIO deployments keep working; the warning makes the exposure visible.
const plaintextEndpointWarning = "backup S3 endpoint uses plain http to a host that is not loopback or a private IP address; access keys and backup archives travel unencrypted, use https unless the network path is trusted"

type backupSettingsReader interface {
	Settings(context.Context) (backup.StorageSettings, error)
}

func warnPlaintextBackupEndpoint(ctx context.Context, controller backupSettingsReader, options Options) {
	if options.Logger == nil {
		return
	}
	settings, err := controller.Settings(ctx)
	if err != nil || !settings.PlaintextEndpoint {
		return
	}
	options.Logger.WarnContext(ctx, plaintextEndpointWarning, "endpoint", settings.Endpoint)
}
