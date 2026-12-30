package pgbase

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/jobs"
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
}

type BackupS3Options struct {
	Bucket, Prefix, Region, Endpoint, AccessKey, SecretKey string
	UsePathStyle                                           bool
}

type RestoreTarget = backup.Target

// ErrActivationOutcomeUnknown tells custom activation code to retain a target
// when it cannot prove whether an external supervisor already activated it.
var ErrActivationOutcomeUnknown = backup.ErrActivationOutcomeUnknown

// Both serving modes read the same persisted storage settings. Only the
// managed host keeps its controller alive through a database replacement.
func newBackupController(ctx context.Context, pool *database.Pool, options Options) (*backup.StorageController, error) {
	s3 := options.Backups.S3
	driver := "local"
	if s3.Bucket != "" {
		driver = "s3"
	}
	local := backup.NewLocalRepository(options.Backups.Directory)
	controller, err := backup.NewStorageController(ctx, pool, options.TokenSecret, local, backup.StorageConfig{
		Driver:       driver,
		Bucket:       s3.Bucket,
		Prefix:       s3.Prefix,
		Region:       s3.Region,
		Endpoint:     s3.Endpoint,
		AccessKey:    s3.AccessKey,
		SecretKey:    s3.SecretKey,
		UsePathStyle: s3.UsePathStyle,
		Retention:    options.Backups.Retention,
	})
	if err != nil {
		return nil, err
	}
	warnPlaintextBackupEndpoint(ctx, controller, options)
	return controller, nil
}

func backupManagerOptions(options Options, controller *backup.StorageController, alerter *backupFailureAlerter) backup.ManagerOptions {
	return backup.ManagerOptions{
		Directory:  options.Backups.Directory,
		Repository: controller,
		Retention:  options.Backups.Retention,
		Lifecycle:  backupLifecycle(options.Hooks),
		LogError: func(ctx context.Context, err error) {
			options.Logger.ErrorContext(ctx, "backup operation failed", "error", err)
		},
		OnFailure: alerter.Notify,
	}
}

// RunManaged owns its manager across database switches. A standalone App
// closes its own manager. Either way the schedule belongs to this App.
func (app *App) configureBackups(ctx context.Context, deps *api.Dependencies, files *filestore.Service, worker *jobs.Service) error {
	manager := app.options.Backups.manager
	if manager == nil {
		if err := validateBackupOptions(app.options.Backups); err != nil {
			return err
		}
		if app.options.Backups.Directory != "" {
			var err error
			manager, err = app.newBackupManager(ctx, files)
			if err != nil {
				return err
			}
			app.backupManager = manager
		}
	}
	if manager != nil {
		deps.Backups = manager
		deps.BackupStorageAdministration = app.options.Backups.controller
	}
	reconcile, err := installManagedBackupSchedule(ctx, worker, manager, app.runtimeSettings, app.options.Logger)
	if err != nil {
		return fmt.Errorf("install managed backup schedule: %w", err)
	}
	app.backupSchedule = reconcile
	return nil
}

func (app *App) newBackupManager(ctx context.Context, files *filestore.Service) (*backup.Manager, error) {
	options, pool := app.options, app.pool
	var objects backup.ObjectSource
	if files != nil {
		objects = files
	}
	controller, err := newBackupController(ctx, pool, options)
	if err != nil {
		return nil, err
	}
	app.options.Backups.controller = controller
	managerOptions := backupManagerOptions(options, controller, newBackupFailureAlerter(pool, options))
	recorder := app.recorder
	managerOptions.OnFinish = func(ctx context.Context, job backup.Job) {
		recordBackupJob(ctx, recorder, job)
	}
	managerOptions.Create = func(ctx context.Context, destination string) error {
		return backup.CreateOnline(ctx, destination, options.DatabaseURL, objects)
	}
	managerOptions.Restore = options.restoreBackup
	return backup.NewManager(managerOptions)
}

func (options Options) restoreBackup(ctx context.Context, directory string) error {
	if options.Backups.Activate == nil {
		return errors.New("restore activation requires RunManaged or BackupOptions.Activate")
	}
	target, err := backup.RestoreNew(ctx, directory, options.DatabaseURL, filepath.Join(options.Backups.Directory, "targets"))
	if err != nil {
		return err
	}
	err = options.Backups.Activate(ctx, target)
	if err == nil || errors.Is(err, ErrActivationOutcomeUnknown) {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
	defer cancel()
	return errors.Join(err, backup.DiscardTarget(cleanup, target))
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
