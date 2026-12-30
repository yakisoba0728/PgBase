package pgbase

import (
	"context"
	"fmt"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/mailer"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
	"github.com/yakisoba0728/PgBase/internal/serviceauth"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

// All user endpoints share one implementation and the same hook decoration.
type userEndpoints interface {
	api.UserAuth
	api.EmailActions
	api.AuthCollections
	api.AuthAdministration
	api.AuthFactors
}

func (app *App) configureIdentity(ctx context.Context, deps *api.Dependencies) (*userauth.Service, mailer.Sender, error) {
	o := app.options
	admin := adminauth.NewService(app.pool, adminauth.NewArgon2idPasswords(), o.TokenSecret, o.SetupToken, o.AdminSessionTTL, nil)
	admin.ConfigureMailMonitor(mailer.NewMonitor(o.Logger, deps.Metrics))
	limits, err := app.configureRuntimeSettings(ctx, admin, deps.Metrics)
	if err != nil {
		return nil, nil, err
	}
	deps.AdminAuth = admin
	deps.APIRateLimits = limits
	deps.RuntimeSettings = app.runtimeSettings
	deps.RequestLog = app.requestLog

	users, sender, err := app.configureUsers(deps)
	if err != nil {
		return nil, nil, err
	}
	app.mailQueues = []queuedMail{admin, users}
	if sender != nil {
		if err := admin.ConfigurePasswordReset(sender, o.PublicURL.String(), time.Hour); err != nil {
			return nil, nil, fmt.Errorf("configure administrator password reset: %w", err)
		}
		if err := admin.ConfigureEmailOTP(sender, 5*time.Minute); err != nil {
			return nil, nil, fmt.Errorf("configure administrator email OTP: %w", err)
		}
	}
	cleaner := adminauth.NewCleaner(app.pool, nil, o.Logger)
	cleaner.SetUserCleanup(users.CleanExpiredCredentials)
	app.cleaner = cleaner
	return users, sender, nil
}

func (app *App) configureUsers(deps *api.Dependencies) (*userauth.Service, mailer.Sender, error) {
	pool, options := app.pool, app.options
	auth := userauth.NewService(pool, adminauth.NewArgon2idPasswords(), options.TokenSecret, 24*time.Hour)
	auth.ConfigureMailMonitor(mailer.NewMonitor(options.Logger, deps.Metrics))
	applyRatePolicy := func(value runtimesettings.Settings) {
		p := value.RateLimits.User
		_ = auth.ConfigureRatePolicy(userauth.RatePolicy{
			AccountMaxFailures:             p.AccountMaxFailures,
			NetworkMaxFailures:             p.NetworkMaxFailures,
			RegistrationNetworkMaxFailures: p.RegistrationNetworkMaxFailures,
			Window:                         time.Duration(p.WindowSeconds) * time.Second,
			Block:                          time.Duration(p.BlockSeconds) * time.Second,
		})
	}
	applyRatePolicy(deps.RuntimeSettings.Get())
	deps.RuntimeSettings.Subscribe(applyRatePolicy)
	if options.Hooks != nil {
		auth.ConfigureMailerDecorator(func(sender mailer.Sender) mailer.Sender { return hookedMailer{options.Hooks, sender} })
	}
	if options.PublicURL != nil {
		if err := auth.ConfigureEmailActionBaseURL(options.PublicURL.String(), time.Hour); err != nil {
			return nil, nil, err
		}
	}
	var extensionMailer mailer.Sender
	if options.SMTP.Address != "" {
		sender, err := mailer.NewSMTP(options.SMTP.config())
		if err != nil {
			return nil, nil, err
		}
		if err := auth.ConfigureEmailActions(sender, options.PublicURL.String(), time.Hour); err != nil {
			return nil, nil, err
		}
		extensionMailer = sender
		if options.Hooks != nil {
			extensionMailer = hookedMailer{options.Hooks, extensionMailer}
		}
	}
	if len(options.OAuthProviders) > 0 {
		providers, err := oauthProviders(options.OAuthProviders)
		if err != nil {
			return nil, nil, err
		}
		if err := auth.ConfigureOAuth(providers, options.OAuthRedirects, 5*time.Minute); err != nil {
			return nil, nil, err
		}
	}
	auth.ConfigureOAuthRegistration(options.UserRegistrationEnabled)
	auth.ConfigureDefaultRegistration(options.UserRegistrationEnabled)
	var endpoints userEndpoints = auth
	if options.Hooks != nil {
		endpoints = hookedUserAuth{Service: auth, registry: options.Hooks}
	}
	deps.UserAuth = endpoints
	deps.EmailActions = endpoints
	deps.AuthCollections = endpoints
	deps.AuthAdministration = endpoints
	deps.AuthFactors = endpoints
	deps.ServiceTokens = serviceauth.NewService(pool, options.TokenSecret)
	deps.RecordAccess = recordaccess.NewService(pool)
	deps.UserRegistrationEnabled = options.UserRegistrationEnabled
	return auth, extensionMailer, nil
}
