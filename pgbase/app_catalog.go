package pgbase

import (
	"context"
	"errors"
	"fmt"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

func (app *App) openDatabase(ctx context.Context) error {
	o := app.options
	gate, err := database.TryBackupGate(ctx, o.DatabaseURL, false, o.AllowInsecureDatabase)
	if err != nil {
		return fmt.Errorf("acquire PostgreSQL writer gate: %w", err)
	}
	app.backupGate = gate
	if err := gate.AdmitApplication(ctx); err != nil {
		return fmt.Errorf("acquire PostgreSQL application admission: %w", err)
	}
	pool, err := database.Open(ctx, o.DatabaseURL, o.StatementTimeout, o.AllowInsecureDatabase)
	if err != nil {
		return fmt.Errorf("open PostgreSQL pool: %w", err)
	}
	app.pool = pool
	return nil
}

type catalogPreflight func(context.Context, *database.Pool, *schema.Cache) error

var errMigrationsNotCurrent = errors.New("system migrations are not current")

// Auto-migration bootstraps empty databases. Moving an existing installation
// across a compatibility boundary requires the explicit migration job.
func (app *App) loadCatalog(ctx context.Context, runner *migrate.Runner, preflight catalogPreflight) error {
	app.schemaCache = &schema.Cache{}
	verify := func() error {
		if err := preflight(ctx, app.pool, app.schemaCache); err != nil {
			return fmt.Errorf("verify schema catalog rollout: %w", err)
		}
		return nil
	}
	if app.options.AutoMigrate {
		if err := verify(); err != nil {
			return err
		}
		if err := bootstrapEmptyDatabase(ctx, runner); err != nil {
			return err
		}
	}
	if err := checkMigrations(ctx, runner); err != nil {
		return err
	}
	return verify()
}

// Managed backups need the system tables before opening their controller.
// They follow the application's rule against upgrading a populated database.
func bootstrapEmptyDatabase(ctx context.Context, runner *migrate.Runner) error {
	before, err := runner.Status(ctx)
	if err != nil {
		return fmt.Errorf("read system migration status before auto-migration: %w", err)
	}
	switch {
	case before.Current == 0:
		if err := runner.Up(ctx); err != nil {
			return fmt.Errorf("apply system migrations: %w", err)
		}
	case !before.Compatible:
		return errMigrationsNotCurrent
	}
	return nil
}

// Readiness and startup accept exactly the same system migration history.
func checkMigrations(ctx context.Context, runner *migrate.Runner) error {
	status, err := runner.Status(ctx)
	if err != nil {
		return fmt.Errorf("read system migration status: %w", err)
	}
	if !status.Compatible {
		return errMigrationsNotCurrent
	}
	return nil
}

func newReadiness(ctx context.Context, pool *database.Pool, runner *migrate.Runner, metrics *observability.Metrics) *readinessState {
	metrics.Record(ctx, observability.ReadinessEvent(observability.ReadinessDatabase, true))
	metrics.Record(ctx, observability.ReadinessEvent(observability.ReadinessMigrations, true))
	return &readinessState{recorder: metrics, dependencies: []api.Readiness{
		namedReadiness{name: "database", check: readinessFunc(pool.Ping)},
		namedReadiness{name: "migrations", check: readinessFunc(func(ctx context.Context) error {
			return checkMigrations(ctx, runner)
		})},
	}}
}
