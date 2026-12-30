package pgbase

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/publicsite"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/sqlconsole"
	"github.com/yakisoba0728/PgBase/internal/usermigrate"
)

type App struct {
	recorder               observability.Recorder
	schemaCache            *schema.Cache
	backupManager          *backup.Manager
	requestLog             *observability.RequestLog
	realtimeBroker         *api.ApplicationRealtimeBroker
	runtimeSettings        *runtimesettings.Controller
	backupSchedule         func(context.Context)
	options                Options
	pool                   *database.Pool
	records                *recordops.Service
	backupGate             *database.BackupGate
	handler                http.Handler
	publicSite             *publicsite.Handler
	mailQueues             []queuedMail
	httpServer             *http.Server
	challengeServer        *http.Server
	readiness              *readinessState
	cleaner                backgroundRunner
	recordCleaner          backgroundRunner
	realtimeWorker         backgroundRunner
	jobWorker              backgroundRunner
	fileWorker             backgroundRunner
	storageMigrationWorker backgroundRunner
	schemaOperations       backgroundRunner
	schemaListener         backgroundRunner
	membershipWriter       backgroundRunner
	systemStatus           backgroundRunner
	schemaHealth           backgroundRunner
	userMigrationSources   backgroundRunner
	userMigrationRecorder  *usermigrate.AutoRecorder
	sqlConsole             *sqlconsole.Service
	javaScriptRuntime      *javaScriptRuntime
	extensions             *extensionBridge
	listen                 func(string, string) (net.Listener, error)
	serve                  func(net.Listener) error
	startChallenge         func() error
	shutdownMu             sync.Mutex
	shutdownStarted        bool
	shutdownDone           chan struct{}
	realtimeContext        context.Context
	cancelRealtime         context.CancelFunc

	lifecycleMu      sync.Mutex
	lifecycleState   appLifecycleState
	lifecycleClosing chan struct{}
	startupDone      chan struct{}

	closeMu            sync.Mutex
	closeErr           error
	backgroundCancel   context.CancelFunc
	backgroundStopping <-chan struct{}
	backgroundDone     chan struct{}
	backgroundErr      error
}

// queuedMail is a service that sends mail from a queue after the request that
// caused it has answered. Shutdown lets that mail finish before the database
// pool closes.
type queuedMail interface {
	WaitForQueuedMail(context.Context) error
}

type appLifecycleState uint8

const (
	appLifecycleInactive appLifecycleState = iota
	appLifecycleStarting
	appLifecycleRunning
	appLifecycleClosing
	appLifecycleClosed
)

var (
	errAppAlreadyStarted = errors.New("pgbase app has already been started")
	errAppClosed         = errors.New("pgbase app is closing or closed")
)

// Handler returns the application's HTTP handler without starting a listener.
// Call Start before serving it through a caller-owned HTTP server. Run starts
// the same background lifecycle and uses pgBase's built-in server instead.
func (a *App) Handler() http.Handler { return a.handler }

// Start starts pgBase background components for a caller-owned HTTP server.
// A started application cannot subsequently be passed to Run; call Close when
// the caller-owned server has stopped.
//
// The context cancels background work directly, and pgBase cannot order that
// against a server it does not own. A context tied to SIGTERM therefore stops
// the listener and the membership heartbeat while the caller's requests are
// still draining; Run escapes this only because it owns the server and drains
// first. Pass a context that outlives the server and shut down through Close,
// which drains before it cancels.
func (a *App) Start(ctx context.Context) error {
	stopping, err := a.start(ctx, nil)
	if err != nil {
		return err
	}
	go func() {
		<-stopping
		a.readiness.setAccepting(context.Background(), false)
	}()
	return nil
}

// Run serves HTTP until the context is cancelled, the server is closed, or it
// encounters an operational error. If a startup hook rejects the attempt,
// the caller may retry Run or must call Close to release the inactive app.
func (a *App) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	serverDone := make(chan error, 1)
	stopping, err := a.start(ctx, serverDone)
	if err != nil {
		return err
	}
	select {
	case serverErr := <-serverDone:
		return a.shutdown(serverErr, nil)
	case <-stopping:
	case <-ctx.Done():
	}
	// Close joins the background result after HTTP requests finish draining.
	return a.shutdown(nil, serverDone)
}

// start owns one startup attempt. A caller-owned server passes no result
// channel, so it runs the same hooks and workers without binding a listener.
func (a *App) start(ctx context.Context, serverDone chan<- error) (stopping <-chan struct{}, err error) {
	if a == nil || a.httpServer == nil {
		return nil, errors.New("pgbase app is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	startup, err := a.beginStartup()
	if err != nil {
		return nil, err
	}
	serving := serverDone != nil
	finish, err := a.beginApplicationStart(ctx, serving)
	if err != nil {
		finish(err)
		a.abortStartup(startup)
		return nil, err
	}
	defer func() { finish(err) }()

	var listener net.Listener
	if serving {
		listener, err = a.openListener()
		if err != nil {
			a.finishStartup()
			closeCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout())
			defer cancel()
			return nil, errors.Join(err, a.Close(closeCtx))
		}
		// For a server we own, SIGTERM starts the drain. The workers and
		// membership lease must outlive requests that are already running.
		ctx = context.WithoutCancel(ctx)
	}
	stopping, activated := a.activate(ctx, listener, serverDone, startup)
	if !activated {
		return nil, errAppClosed
	}
	return stopping, nil
}

func (a *App) shutdownTimeout() time.Duration {
	if a.options.ShutdownTimeout > 0 {
		return a.options.ShutdownTimeout
	}
	return defaultShutdownTimeout
}

// shutdown is the one exit Run takes, whatever ended it: readiness goes false
// so nothing new arrives, Close drains HTTP before it cancels background work,
// and only then is the HTTP server result collected.
func (a *App) shutdown(serverErr error, awaitServer <-chan error) error {
	a.readiness.setAccepting(context.Background(), false)
	closeCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout())
	defer cancel()
	closeErr := a.Close(closeCtx)
	// A caller timeout can win the race with the cleanup goroutine. In
	// that case Close has not yet joined the worker failure that woke Run.
	if closeErr != nil && closeErr == closeCtx.Err() {
		a.closeMu.Lock()
		closeErr = errors.Join(a.backgroundErr, closeErr)
		a.closeMu.Unlock()
	}
	if awaitServer != nil {
		serverErr = waitForServer(closeCtx, awaitServer)
	}
	if errors.Is(serverErr, http.ErrServerClosed) {
		serverErr = nil
	}
	return errors.Join(serverErr, closeErr)
}

func (a *App) beginStartup() (chan struct{}, error) {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleClosing == nil {
		a.lifecycleClosing = make(chan struct{})
	}
	switch a.lifecycleState {
	case appLifecycleInactive:
		a.lifecycleState = appLifecycleStarting
		a.startupDone = make(chan struct{})
		return a.startupDone, nil
	case appLifecycleStarting, appLifecycleRunning:
		return nil, errAppAlreadyStarted
	default:
		return nil, errAppClosed
	}
}

// activate publishes the running lifecycle under one lock so a concurrent
// Close either wins outright or waits for a fully started application. A nil
// listener is the caller-owned Start path, which serves no pgBase listener.
func (a *App) activate(ctx context.Context, listener net.Listener, serverDone chan<- error, startupDone chan struct{}) (<-chan struct{}, bool) {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleState != appLifecycleStarting || a.startupDone != startupDone {
		if listener != nil {
			_ = listener.Close()
		}
		a.completeStartupLocked(startupDone)
		return nil, false
	}
	stopping := a.startBackground(ctx)
	if listener != nil {
		serve := a.serve
		if serve == nil {
			serve = a.httpServer.Serve
		}
		go func() { serverDone <- serve(listener) }()
	}
	a.readiness.setAccepting(ctx, true)
	a.lifecycleState = appLifecycleRunning
	a.completeStartupLocked(startupDone)
	return stopping, true
}

func (a *App) finishStartup() {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	a.completeStartupLocked(a.startupDone)
}

func (a *App) abortStartup(startupDone chan struct{}) {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleState == appLifecycleStarting && a.startupDone == startupDone {
		a.lifecycleState = appLifecycleInactive
	}
	a.completeStartupLocked(startupDone)
}

func (a *App) completeStartupLocked(startupDone chan struct{}) {
	if startupDone == nil || a.startupDone != startupDone {
		return
	}
	close(startupDone)
	a.startupDone = nil
}

// realtimeDrainContext is captured only by realtime streams, so stopping
// streams leaves ordinary in-flight requests eligible for graceful drain.
func (a *App) realtimeDrainContext() context.Context {
	a.shutdownMu.Lock()
	defer a.shutdownMu.Unlock()
	return a.realtimeContext
}

func (a *App) pauseRealtime() {
	a.shutdownMu.Lock()
	defer a.shutdownMu.Unlock()
	if a.cancelRealtime != nil {
		a.cancelRealtime()
	}
}

func (a *App) resumeRealtime() {
	a.shutdownMu.Lock()
	defer a.shutdownMu.Unlock()
	if !a.shutdownStarted {
		a.realtimeContext, a.cancelRealtime = context.WithCancel(context.Background())
	}
}

// Close stops accepting HTTP requests, drains active requests, and closes the
// PostgreSQL pool. It is safe to call more than once.
func (a *App) Close(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.shutdownMu.Lock()
	if !a.shutdownStarted {
		a.shutdownStarted = true
		a.shutdownDone = make(chan struct{})
		if a.cancelRealtime != nil {
			a.cancelRealtime()
		}
		startupDone := a.beginClose()
		a.readiness.setAccepting(context.Background(), false)
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout())
		go func() {
			defer cancelCleanup()
			a.closeResources(cleanupCtx, startupDone, a.shutdownDone)
		}()
	}
	done := a.shutdownDone
	a.shutdownMu.Unlock()

	// A shutdown that finished as the deadline passed reports its own result,
	// not the deadline.
	select {
	case <-done:
	case <-ctx.Done():
		select {
		case <-done:
		default:
			return ctx.Err()
		}
	}
	a.closeMu.Lock()
	defer a.closeMu.Unlock()
	return a.closeErr
}

func (a *App) closeResources(ctx context.Context, startupDone <-chan struct{}, done chan struct{}) {
	terminateFinish, terminateErr := a.beginApplicationTerminate(ctx)
	var closeErr error
	closeErr = errors.Join(closeErr, terminateErr)
	if err := waitForDone(ctx, startupDone, "application startup"); err != nil {
		closeErr = errors.Join(closeErr, err)
	}

	a.closeMu.Lock()
	backgroundCancel := a.backgroundCancel
	backgroundDone := a.backgroundDone
	a.closeMu.Unlock()

	// Drain HTTP before cancelling background work. Readiness is already
	// false, so no new request arrives, but the requests still in flight may
	// depend on a cleaner, the schema listener or the membership writer lease.
	// Cancelling those first would fail requests that were about to succeed.
	closeErr = errors.Join(closeErr, drainHTTP(ctx, a.httpServer), drainHTTP(ctx, a.challengeServer))
	if backgroundCancel != nil {
		backgroundCancel()
	}
	if err := waitForDone(ctx, backgroundDone, "background components"); err != nil {
		closeErr = errors.Join(closeErr, err)
	}
	closeErr = errors.Join(closeErr, a.closeServices(ctx))

	a.closeMu.Lock()
	a.closeErr = errors.Join(closeErr, a.backgroundErr)
	finalErr := a.closeErr
	a.closeMu.Unlock()
	terminateFinish(finalErr)
	a.lifecycleMu.Lock()
	a.lifecycleState = appLifecycleClosed
	a.lifecycleMu.Unlock()
	close(done)
}

// closeServices is shared by failed construction and normal shutdown. The app
// owns each resource as soon as it is acquired; dependencies close last.
func (a *App) closeServices(ctx context.Context) error {
	var closeErr error
	for _, queue := range a.mailQueues {
		if err := queue.WaitForQueuedMail(ctx); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("wait for queued mail: %w", err))
		}
	}
	if a.backupManager != nil {
		closeErr = errors.Join(closeErr, a.backupManager.Shutdown(ctx))
	}
	if a.requestLog != nil {
		closeErr = errors.Join(closeErr, a.requestLog.Shutdown(ctx))
	}
	if a.sqlConsole != nil {
		closeErr = errors.Join(closeErr, a.sqlConsole.Close(ctx))
	}
	if a.javaScriptRuntime != nil {
		closeErr = errors.Join(closeErr, a.javaScriptRuntime.Close(ctx))
	}
	if a.publicSite != nil {
		closeErr = errors.Join(closeErr, a.publicSite.Close())
	}
	if a.pool != nil {
		if err := a.pool.CloseContext(ctx); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("close PostgreSQL pool: %w", err))
		}
	}
	if a.backupGate != nil {
		if err := a.backupGate.Close(ctx); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("release PostgreSQL writer gate: %w", err))
		}
	}
	return closeErr
}

func waitForDone(ctx context.Context, done <-chan struct{}, component string) error {
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for %s: %w", component, ctx.Err())
	}
}

func waitForServer(ctx context.Context, serverDone <-chan error) error {
	select {
	case err := <-serverDone:
		return err
	default:
	}
	select {
	case err := <-serverDone:
		return err
	case <-ctx.Done():
		return fmt.Errorf("wait for HTTP server: %w", ctx.Err())
	}
}

func (a *App) beginClose() <-chan struct{} {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleClosing == nil {
		a.lifecycleClosing = make(chan struct{})
	}
	if a.lifecycleState < appLifecycleClosing {
		a.lifecycleState = appLifecycleClosing
		close(a.lifecycleClosing)
	}
	return a.startupDone
}
