package pgbase

import (
	"context"
	"fmt"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/mailer"
	"github.com/yakisoba0728/PgBase/internal/membership"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/query"
	"github.com/yakisoba0728/PgBase/internal/realtime"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/userauth"
	"github.com/yakisoba0728/PgBase/internal/usermigrate"
)

// New validates options, establishes PostgreSQL connectivity, verifies the
// system schema, and builds an inactive HTTP application. It does not start
// pgBase background workers or an HTTP listener; the PostgreSQL pool may run
// its own internal maintenance goroutines. Callers must invoke Start or Run.
func New(ctx context.Context, options Options) (*App, error) {
	return newWithCatalogPreflight(ctx, options, schema.PreflightCatalog)
}

func newWithCatalogPreflight(
	ctx context.Context,
	options Options,
	preflight catalogPreflight,
) (*App, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := options.Normalized()
	if err != nil {
		return nil, err
	}
	app := &App{options: normalized}
	constructed := false
	defer func() {
		if !constructed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), normalized.ShutdownTimeout)
			defer cancel()
			_ = app.closeServices(cleanup)
		}
	}()
	if err := app.prepareScripts(); err != nil {
		return nil, err
	}
	if err := app.openDatabase(ctx); err != nil {
		return nil, err
	}
	if err := app.configureServices(ctx, preflight); err != nil {
		return nil, err
	}
	if err := app.configureHTTP(); err != nil {
		return nil, err
	}
	constructed = true
	return app, nil
}

// Each setup step installs its routes, claims its resources for cleanup and
// registers its workers. Nothing starts serving until every step succeeds.
func (app *App) configureServices(ctx context.Context, preflight catalogPreflight) error {
	o := app.options
	deps := api.Dependencies{
		Logger:                 o.Logger,
		CORSAllowedOrigins:     o.CORSAllowedOrigins,
		CustomRoutes:           o.CustomRoutes,
		PublicURL:              o.PublicURL,
		TrustedProxies:         o.TrustedProxies,
		SchemaApplyTimeout:     o.SchemaApplyTimeout,
		MaximumFileUploadBytes: o.Files.MaximumBytes + 64<<10,
		SettingsLifecycle:      settingsLifecycleHooks{o.Hooks},
	}
	if o.Hooks != nil {
		deps.RealtimeLifecycle = realtimeLifecycleHooks{o.Hooks}
		deps.LifecycleHooks = o.Hooks
	}
	if len(o.MetricsToken) != 0 {
		deps.Metrics = observability.NewMetrics(app.pool.Stats)
		// Only the handler, which hashes its token, crosses into the router.
		deps.MetricsExposition = deps.Metrics.Handler(o.MetricsToken)
	}
	app.recorder = optionalRecorder(deps.Metrics)
	schemas, err := app.configureRecords(ctx, &deps, preflight)
	if err != nil {
		return err
	}
	if o.SQLConsole != nil {
		app.sqlConsole, deps.SQLConsole, err = newSQLConsole(ctx, app.pool, app.schemaCache.Load(), o)
		if err != nil {
			return err
		}
	}
	deps.AdminUI, deps.PublicStatic, err = app.siteHandlers()
	if err != nil {
		return err
	}
	jobs, err := newJobService(ctx, app.pool, o, app.recorder)
	if err != nil {
		return err
	}
	if jobs != nil {
		app.jobWorker = jobs
		deps.Jobs = jobs
	}
	if err := app.configureRealtime(&deps, schemas); err != nil {
		return err
	}
	users, sender, err := app.configureIdentity(ctx, &deps)
	if err != nil {
		return err
	}
	schemas.SetAuthExecutablePolicyValidator(users)
	files, objects, err := app.configureFiles(ctx, &deps, schemas)
	if err != nil {
		return err
	}
	app.configureExtensions(users, sender, files, objects)
	if err := app.configureBackups(ctx, &deps, files, jobs); err != nil {
		return err
	}
	handler, err := api.NewRouter(deps)
	if err != nil {
		return err
	}
	app.handler = requestHooks(o.Hooks, handler)
	app.lifecycleClosing = make(chan struct{})
	app.resumeRealtime()
	bindRuntimeSettingsLifecycle(app, app.runtimeSettings)
	app.extensions.appControl = newExtensionAppControl(app, o.JavaScript)
	return nil
}

func (app *App) configureRecords(ctx context.Context, deps *api.Dependencies, preflight catalogPreflight) (*schema.Service, error) {
	o, pool := app.options, app.pool
	runner := migrate.NewWithRecorder(pool, o.Logger, deps.Metrics)
	if err := app.loadCatalog(ctx, runner, preflight); err != nil {
		return nil, err
	}
	schemas := schema.NewService(pool, app.schemaCache, deps.Metrics, o.TokenSecret)
	schemas.SetRuleSourceRewriter(query.RewriteAccessRuleSource)
	if o.UserMigrationAutoRecordDirectory != "" {
		recorder, err := usermigrate.NewAutoRecorder(pool, o.UserMigrationAutoRecordDirectory, o.Logger)
		if err != nil {
			return nil, fmt.Errorf("initialize automatic user migration recorder: %w", err)
		}
		schemas.SetMigrationRecorder(recorder)
		app.userMigrationRecorder = recorder
		app.userMigrationSources = recorder
	}
	if o.Hooks != nil {
		schemas.SetCollectionMutationLifecycle(schemaLifecycleHooks{o.Hooks})
	}
	listener := schema.NewListener(pool, app.schemaCache, deps.Metrics, schemas)
	writer, err := membership.RegisterWriter(ctx, membership.New(pool), membership.WriterC)
	if err != nil {
		return nil, fmt.Errorf("register record membership writer: %w", err)
	}
	app.schemaOperations = schemas
	app.schemaListener = listener
	app.membershipWriter = writer
	app.readiness = newReadiness(ctx, pool, runner, deps.Metrics)
	app.readiness.dependencies = append(app.readiness.dependencies, listener,
		namedReadiness{name: "record membership writer", check: writer})
	status := newSystemStatusSampler(pool, runner, app.schemaCache, listener)
	health := newSchemaHealthSampler(pool, runner)
	app.systemStatus = status
	app.schemaHealth = health
	app.records = recordops.NewService(pool, schemas, o.TokenSecret, o.Logger, deps.Metrics, writer)
	app.records.SetHooks(applicationMutationHooks(o))
	app.records.SetTransactionValidators([]recordops.TransactionValidator{requiredFileValidator{schemas: schemas}})
	app.recordCleaner = recordops.NewIdempotencyCleaner(pool, o.Logger)
	deps.Readiness = app.readiness
	deps.System = status
	deps.SchemaHealth = health
	deps.Schema = schemas
	deps.Records = app.records
	deps.RecordRules = recordaccess.NewRuleService(pool, schemas)
	return schemas, nil
}

func (app *App) configureRealtime(deps *api.Dependencies, schemas *schema.Service) error {
	service := realtime.NewService(app.pool, app.options.Logger, schemas)
	service.SetRecorder(app.recorder)
	if err := service.SetOutboxRetention(app.options.Operations.RealtimeOutboxRetention); err != nil {
		return fmt.Errorf("configure realtime outbox retention: %w", err)
	}
	deps.Metrics.SetBackgroundSampler(backgroundSampler(app.pool, service))
	app.realtimeBroker = api.NewApplicationRealtimeBroker()
	app.realtimeWorker = service
	deps.Realtime = service
	deps.RealtimeDrainContext = app.realtimeDrainContext
	deps.ApplicationRealtimeBroker = app.realtimeBroker
	return nil
}

func (app *App) configureExtensions(users *userauth.Service, sender mailer.Sender, files *filestore.Service, objects filestore.ObjectStore) {
	o := app.options
	bridge := &extensionBridge{
		records: app.records, files: files, mailer: sender,
		authMail: users, authAPI: users,
		logger: o.Logger, hooks: o.Hooks, templates: o.Templates,
		requestLog: app.requestLog,
	}
	if o.JavaScript != nil {
		bridge.hostPolicy = newExtensionHostPolicy(o.JavaScript.Host)
		bridge.maximumOutputBytes = o.JavaScript.MaximumOutputBytes
	}
	if objects != nil {
		bridge.objects = &ExtensionObjects{store: objects, pool: app.pool, maximumBytes: o.Files.MaximumBytes, hooks: o.Hooks}
	}
	if o.EnableTrustedDatabaseAccess {
		bridge.database = &TrustedDatabase{pool: app.pool}
	}
	if app.javaScriptRuntime != nil {
		app.javaScriptRuntime.bridge = bridge
	}
	app.extensions = bridge
}

func (app *App) prepareScripts() error {
	options := &app.options
	if options.JavaScript == nil {
		return nil
	}
	javascript, err := prepareJavaScript(*options.JavaScript)
	if err != nil {
		return fmt.Errorf("initialize JavaScript: %w", err)
	}
	app.javaScriptRuntime = javascript
	if err := installJavaScriptRoutes(options, javascript); err != nil {
		return err
	}
	if len(javascript.bundle.Manifest().Hooks) > 0 && options.Hooks == nil {
		options.Hooks = &HookRegistry{}
	}
	if err := javascript.installHooks(options.Hooks); err != nil {
		return err
	}
	return installJavaScriptJobs(options, javascript)
}
