package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/pgbase"
)

// databaseRuntime is the configuration, redacting logger and connection pool a
// database command needs. Every such command bootstraps through openDatabase so
// the order of the steps, and the exit code each failure produces, is decided
// once instead of per command.
type databaseRuntime struct {
	options pgbase.Options
	logger  *slog.Logger
	pool    *database.Pool
}

// Close releases the pool. The runtime is unusable afterwards.
func (runtime *databaseRuntime) Close() {
	if runtime != nil && runtime.pool != nil {
		runtime.pool.Close()
	}
}

// bootstrapError says whether the invocation was rejected before it ever
// reached PostgreSQL. Commands that print a machine-readable report use it to
// choose their finding; everyone else just returns it, and the exit code comes
// from the configurationError it wraps.
type bootstrapError struct {
	configuration bool
	err           error
}

func (e bootstrapError) Error() string { return e.err.Error() }

func (e bootstrapError) Unwrap() error { return e.err }

// Both pooled commands and the exclusive backup gate must use the active
// restore target and the same redacting logger before contacting PostgreSQL.
func databaseOptions(env environment, streams IO) (pgbase.Options, error) {
	options, err := config.LoadEnv(env)
	if err != nil {
		return pgbase.Options{}, invalidConfiguration(err)
	}
	options, err = pgbase.ResolveActiveRestoreTarget(options)
	if err != nil {
		return pgbase.Options{}, invalidConfiguration(err)
	}
	options.Logger = observability.NewJSONLogger(streams.stderr())
	return options, nil
}

// openDatabase distinguishes configuration rejection from connection failure
// so callers can report the right diagnostic and exit code.
func openDatabase(ctx context.Context, env environment, streams IO) (*databaseRuntime, error) {
	options, err := databaseOptions(env, streams)
	if err != nil {
		return nil, bootstrapError{configuration: true, err: err}
	}
	pool, err := database.Open(ctx, options.DatabaseURL, options.StatementTimeout, options.AllowInsecureDatabase)
	if err != nil {
		configuration := database.Classify(err) == database.KindValidation
		var reported error = operationError(options.Logger, "open PostgreSQL pool", err)
		if configuration {
			reported = configurationError{err: reported}
		}
		return nil, bootstrapError{
			configuration: configuration,
			err:           reported,
		}
	}
	return &databaseRuntime{options: options, logger: options.Logger, pool: pool}, nil
}

func rejectedBeforeConnecting(err error) bool {
	var bootstrap bootstrapError
	return errors.As(err, &bootstrap) && bootstrap.configuration
}

// operationError logs an operator diagnostic through the redacting JSON logger
// and returns the wrapped cause. Every command failure that has a configured
// logger reports through it, including the pool-configuration rejections that
// exit as configuration errors, so no command exits silently.
func operationError(logger *slog.Logger, message string, err error) error {
	logger.Error(message, "error", err)
	return fmt.Errorf("%s: %w", message, err)
}
