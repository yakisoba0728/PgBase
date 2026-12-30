package pgbase

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/apiratelimit"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
)

// Apply the stored policy before serving, then follow the same controller
// for local updates and changes made by other instances.
func (app *App) configureRuntimeSettings(ctx context.Context, authService *adminauth.Service, metrics *observability.Metrics) (*apiratelimit.Service, error) {
	key := app.options.RuntimeSettingsEncryptionKey
	if len(key) == 0 {
		key = app.options.TokenSecret
	}
	settings, err := runtimesettings.NewWithTrustedProxies(ctx, app.pool, key, app.options.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("initialize runtime settings: %w", err)
	}
	app.runtimeSettings = settings
	app.requestLog = newRequestLog(app.pool, app.options, settings, metrics)
	initial := settings.Get()
	apiLimits := apiratelimit.New(app.pool, app.options.TokenSecret, initial)
	settings.Subscribe(apiLimits.Set)
	applyAdminRatePolicy := func(value runtimesettings.Settings) {
		p := value.RateLimits.Admin
		_ = authService.ConfigureRatePolicy(adminauth.RatePolicy{
			AccountMaxFailures: p.AccountMaxFailures,
			NetworkMaxFailures: p.NetworkMaxFailures,
			Window:             time.Duration(p.WindowSeconds) * time.Second,
			Block:              time.Duration(p.BlockSeconds) * time.Second,
		})
	}
	applyAdminRatePolicy(initial)
	settings.Subscribe(applyAdminRatePolicy)
	// Request diagnostics intentionally never retain IP addresses or auth
	// material. The persisted privacy switches remain a truthful declaration of
	// that fixed redaction boundary while retention is applied live.
	pruneLogs := func(runtimesettings.Settings) {
		retentionCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// The request log warns about a failed cleanup itself.
		_ = app.requestLog.PruneExpired(retentionCtx)
	}
	pruneLogs(initial)
	settings.Subscribe(pruneLogs)
	return apiLimits, nil
}

type runtimeSettingsRefresher struct {
	settings       *runtimesettings.Controller
	logger         *slog.Logger
	backupSchedule func(context.Context)
}

func (r runtimeSettingsRefresher) Run(ctx context.Context) error {
	return sampleLoop(ctx, time.Second, func(ctx context.Context) {
		refreshCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := r.settings.Refresh(refreshCtx); err != nil {
			if ctx.Err() == nil {
				r.logger.ErrorContext(ctx, "refresh runtime settings", "error", err)
			}
			return
		}
		if r.backupSchedule != nil {
			r.backupSchedule(refreshCtx)
		}
	})
}

func bindRuntimeSettingsLifecycle(app *App, settings *runtimesettings.Controller) {
	previous := settings.Get()
	// Controller serializes publication and calls subscribers only after a
	// successful commit or reload. The hook observes the effective snapshot.
	settings.Subscribe(func(current runtimesettings.Settings) {
		before := []any{previous.Batch, previous.Logs, previous.Proxy, previous.Backups, previous.Application, previous.RateLimits}
		after := []any{current.Batch, current.Logs, current.Proxy, current.Backups, current.Application, current.RateLimits}
		names := []string{"batch", "logs", "proxy", "backups", "application", "rateLimits"}
		changed := make([]string, 0, len(names))
		for i, name := range names {
			if !reflect.DeepEqual(before[i], after[i]) {
				changed = append(changed, name)
			}
		}
		previous = current
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		app.NotifySettingsReload(ctx, changed)
	})
}
