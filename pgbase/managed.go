package pgbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/migrate"
)

// RunManaged hosts an application behind a stable HTTP listener. Web restore
// builds and checks a fresh target, drains requests, swaps the app, and retains
// the previous target for recovery. An activation receipt survives restart.
func RunManaged(ctx context.Context, options Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateBackupOptions(options.Backups); err != nil {
		return err
	}
	if options.Backups.Directory == "" {
		app, err := New(ctx, options)
		if err != nil {
			return err
		}
		err = app.Run(ctx)
		// A hook veto leaves a caller-owned App available for another start.
		// Here no caller holds the App. Close it unless Run already started
		// shutdown, in which case its deadline and result must stand.
		app.lifecycleMu.Lock()
		inactive := app.lifecycleState == appLifecycleInactive
		app.lifecycleMu.Unlock()
		if inactive {
			if closeErr := app.shutdown(nil, nil); closeErr != nil {
				return errors.Join(err, closeErr)
			}
		}
		return err
	}
	normalized, err := options.Normalized()
	if err != nil {
		return err
	}
	h := &managedHost{options: normalized}
	if err = h.loadTarget(); err != nil {
		return err
	}
	return h.run(ctx)
}

func (h *managedHost) run(ctx context.Context) (resultErr error) {
	var server *http.Server
	timeout := h.options.ShutdownTimeout
	// The controller pool and app can both change during restore. Close the
	// currently serving pair on every exit, including partial startup.
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		resultErr = errors.Join(resultErr, h.shutdown(shutdown, server))
	}()
	if err := h.configureBackups(ctx); err != nil {
		return err
	}
	app, err := New(ctx, h.options)
	if err != nil {
		return err
	}
	h.app = app
	if err := app.Start(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	listener, err := app.openListener()
	if err != nil {
		return err
	}
	server, serve := managedServer(app, h)
	// The outer listener also owns the challenge server across app swaps.
	h.challengeServer, app.challengeServer = app.challengeServer, nil
	served := make(chan error, 1)
	go func() { served <- serve(listener) }()
	return h.wait(ctx, served)
}

func (h *managedHost) configureBackups(ctx context.Context) error {
	o := h.options
	pool, err := database.Open(ctx, o.DatabaseURL, o.StatementTimeout, o.AllowInsecureDatabase)
	if err != nil {
		return err
	}
	h.controllerPool = pool
	if o.AutoMigrate {
		if err := bootstrapEmptyDatabase(ctx, migrate.New(pool, o.Logger)); err != nil {
			return err
		}
	}
	controller, err := newBackupController(ctx, pool, o)
	if err != nil {
		return err
	}
	h.controller = controller
	h.backupAlerter = newBackupFailureAlerter(pool, o)
	managerOptions := backupManagerOptions(o, controller, h.backupAlerter)
	managerOptions.Create = h.createBackup
	managerOptions.Restore = h.restoreBackup
	managerOptions.OnFinish = h.recordBackupResult
	manager, err := backup.NewManager(managerOptions)
	if err != nil {
		return err
	}
	h.options.Backups.manager = manager
	h.options.Backups.controller = controller
	return nil
}

func (h *managedHost) shutdown(ctx context.Context, server *http.Server) error {
	h.mu.Lock()
	h.shuttingDown = true
	h.maintenance = true
	current, pool, manager := h.app, h.controllerPool, h.options.Backups.manager
	h.mu.Unlock()

	var err error
	if manager != nil {
		err = manager.Shutdown(ctx)
	}
	if current != nil {
		current.pauseRealtime()
		err = errors.Join(err, drainHTTP(ctx, server), drainHTTP(ctx, h.challengeServer), current.Close(ctx))
	}
	return errors.Join(err, pool.CloseContext(ctx))
}

type managedHost struct {
	options         Options
	restore         managedRestoreDependencies
	mu              sync.Mutex
	app             *App
	active          int
	maintenance     bool
	shuttingDown    bool
	drained         chan struct{}
	controller      *backup.StorageController
	controllerPool  *database.Pool
	backupAlerter   *backupFailureAlerter
	challengeServer *http.Server
}

type managedRestoreDependencies struct {
	restoreNew   func(context.Context, string, string, string) (backup.Target, error)
	openDatabase func(context.Context, string, time.Duration, bool) (*database.Pool, error)
	discard      func(context.Context, backup.Target) error
}

func (h *managedHost) restoreDependencies() managedRestoreDependencies {
	deps := h.restore
	if deps.restoreNew == nil {
		deps.restoreNew = backup.RestoreNew
	}
	if deps.openDatabase == nil {
		deps.openDatabase = func(ctx context.Context, databaseURL string, statementTimeout time.Duration, allowInsecure bool) (*database.Pool, error) {
			return database.Open(ctx, databaseURL, statementTimeout, allowInsecure)
		}
	}
	if deps.discard == nil {
		deps.discard = backup.DiscardTarget
	}
	return deps
}

// managedServer copies the already-normalized application listener settings
// while keeping its handler stable across restore activation. TLS state belongs
// to the outer server, so swapping the inner application cannot downgrade an
// HTTPS listener or discard the ACME certificate cache.
func managedServer(app *App, handler http.Handler) (*http.Server, func(net.Listener) error) {
	server := newHTTPServer(app.options.listenAddress(), handler)
	if app.httpServer != nil && app.httpServer.TLSConfig != nil {
		server.TLSConfig = app.httpServer.TLSConfig.Clone()
	}
	return server, serveHTTP(server)
}

func (h *managedHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.maintenance {
		h.mu.Unlock()
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Restore activation in progress. Retry shortly.", http.StatusServiceUnavailable)
		return
	}
	app := h.app
	h.active++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.active--
		if h.active == 0 && h.drained != nil {
			close(h.drained)
			h.drained = nil
		}
		h.mu.Unlock()
	}()
	app.Handler().ServeHTTP(w, r)
}

func (h *managedHost) createBackup(ctx context.Context, destination string) error {
	h.mu.Lock()
	app := h.app
	h.mu.Unlock()
	var source backup.ObjectSource
	if files, ok := app.fileWorker.(*filestore.Service); ok {
		source = files
	}
	return backup.CreateOnline(ctx, destination, app.options.DatabaseURL, source)
}

func (h *managedHost) restoreBackup(ctx context.Context, directory string) (resultErr error) {
	h.mu.Lock()
	options := h.options
	h.mu.Unlock()
	deps := h.restoreDependencies()
	target, err := deps.restoreNew(ctx, directory, options.DatabaseURL, filepath.Join(options.Backups.Directory, "targets"))
	if err != nil {
		return err
	}
	activated := false
	defer func() {
		if activated || h.targetReferenced(target) {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
		defer cancel()
		resultErr = errors.Join(resultErr, deps.discard(cleanup, target))
	}()
	targetPool, err := deps.openDatabase(ctx, target.DatabaseURL, options.StatementTimeout, options.AllowInsecureDatabase)
	if err != nil {
		return err
	}
	defer func() {
		if !activated {
			targetPool.Close()
		}
	}()
	if err = filestore.ResetRestoredStorage(ctx, targetPool); err != nil {
		return err
	}
	if _, err = targetPool.Exec(ctx, `delete from pgbase_meta.backup_storage_operations`); err != nil {
		return err
	}
	nextOptions := options
	nextOptions.DatabaseURL = target.DatabaseURL
	nextOptions.Files = restoredFileOptions(options.Files, target.FilesDirectory)
	// Build and verify all migrations/options before pausing the old target.
	if err = backup.Progress(ctx, "verifying_application"); err != nil {
		return err
	}
	candidate, err := New(ctx, nextOptions)
	if err != nil {
		return err
	}
	defer func() {
		if !activated {
			closeCtx, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
			defer cancel()
			_ = candidate.Close(closeCtx)
		}
	}()
	if err = backup.Progress(ctx, "draining_requests"); err != nil {
		return err
	}
	h.mu.Lock()
	h.maintenance = true
	drained := make(chan struct{})
	if h.active == 0 {
		close(drained)
	} else {
		h.drained = drained
	}
	old := h.app
	h.mu.Unlock()
	old.pauseRealtime()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.shuttingDown {
			if !activated {
				old.resumeRealtime()
			}
			h.maintenance = false
		}
	}()
	drainCtx, cancel := context.WithTimeout(ctx, options.ShutdownTimeout)
	defer cancel()
	select {
	case <-drained:
	case <-drainCtx.Done():
		return errors.New("active requests did not drain before restore activation")
	}
	// Start the isolated candidate before stopping the old app. No HTTP requests
	// are served in this short window, and failure leaves the original app usable.
	if err = candidate.Start(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	if err = backup.Progress(ctx, "activating_target"); err != nil {
		return err
	}
	if err = h.controller.ValidatePool(ctx, targetPool); err != nil {
		return err
	}
	if err = old.backupGate.BeginRestoreActivation(ctx); err != nil {
		return fmt.Errorf("managed restore requires exclusive application access to the source database: %w", err)
	}
	defer func() {
		if !activated {
			cleanup, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
			defer cancel()
			resultErr = errors.Join(resultErr, old.backupGate.CancelRestoreActivation(cleanup))
		}
	}()
	previousControllerPool, err := h.activateTarget(ctx, target, targetPool, candidate, nextOptions)
	if err != nil {
		return err
	}
	activated = true
	closeCtx, closeCancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
	defer closeCancel()
	if err = old.Close(closeCtx); err != nil {
		options.Logger.Error("restored target activated; previous app shutdown failed", "error", err)
	}
	previousControllerPool.Close()
	return nil
}

// Publish the activation receipt and swap ownership under the same lock as
// shutdown. Once shutdown selects its app and pool, a late restore must not
// replace either of them, even if waiting for the manager times out.
func (h *managedHost) activateTarget(ctx context.Context, target RestoreTarget, pool *database.Pool, candidate *App, options Options) (*database.Pool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shuttingDown {
		return nil, errAppClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := h.persistTarget(target); err != nil {
		return nil, err
	}
	previous := h.controllerPool
	h.controller.RebindPool(pool)
	h.backupAlerter.RebindPool(pool)
	h.controllerPool = pool
	h.app = candidate
	h.options = options
	return previous, nil
}

func restoredFileOptions(previous FileOptions, directory string) FileOptions {
	previous.Driver = "local"
	previous.LocalDirectory = directory
	previous.S3Bucket = ""
	previous.S3Region = ""
	previous.S3Endpoint = ""
	previous.S3AccessKey = ""
	previous.S3SecretKey = ""
	previous.S3UsePathStyle = false
	return previous
}

func (h *managedHost) targetPath() string {
	return filepath.Join(h.options.Backups.Directory, "active-target.json")
}

func (h *managedHost) loadTarget() error {
	options, err := ResolveActiveRestoreTarget(h.options)
	if err == nil {
		h.options = options
	}
	return err
}

// ResolveActiveRestoreTarget applies the private activation receipt shared by managed serving and database commands.
func ResolveActiveRestoreTarget(options Options) (Options, error) {
	if options.Backups.Directory == "" {
		return options, nil
	}
	raw, err := os.ReadFile(filepath.Join(options.Backups.Directory, "active-target.json"))
	if os.IsNotExist(err) {
		return options, nil
	}
	if err != nil {
		return options, err
	}
	var target RestoreTarget
	if json.Unmarshal(raw, &target) != nil || target.DatabaseURL == "" || target.FilesDirectory == "" {
		return options, errors.New("invalid private restore activation receipt")
	}
	options.DatabaseURL = target.DatabaseURL
	options.Files = restoredFileOptions(options.Files, target.FilesDirectory)
	return options, nil
}

func (h *managedHost) persistTarget(target RestoreTarget) error {
	raw, err := json.Marshal(target)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(h.options.Backups.Directory, ".activation-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err = file.Chmod(0600); err != nil {
		_ = file.Close()
		return err
	}
	_, err = file.Write(raw)
	err = errors.Join(err, file.Sync(), file.Close())
	if err != nil {
		return err
	}
	if err = backup.DurableRename(name, h.targetPath()); err != nil {
		return fmt.Errorf("persist restore activation: %w", err)
	}
	return nil
}

func (h *managedHost) wait(ctx context.Context, served <-chan error) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ticker.C:
			if err := h.backgroundStatus(); err != nil {
				return err
			}
		}
	}
}

// Hold the host lock through the nonblocking check. Otherwise restore can
// swap and close the selected app and look like an unexpected worker exit.
func (h *managedHost) backgroundStatus() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.maintenance {
		return nil
	}
	app := h.app
	app.closeMu.Lock()
	defer app.closeMu.Unlock()
	select {
	case <-app.backgroundStopping:
		if app.backgroundErr != nil {
			return app.backgroundErr
		}
		return errors.New("application background work stopped")
	default:
		return nil
	}
}

// A failed sync after rename can leave a visible activation receipt. Preserve
// both targets in that indeterminate case; deleting its target would make a
// subsequent restart point at a database we just destroyed.
func (h *managedHost) targetReferenced(target RestoreTarget) bool {
	raw, err := os.ReadFile(h.targetPath())
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	var saved RestoreTarget
	if json.Unmarshal(raw, &saved) != nil {
		return true
	}
	return saved.DatabaseURL == target.DatabaseURL
}
