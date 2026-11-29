package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/backup"
	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/pgbase"
)

func runBackup(ctx context.Context, args []string, env environment, streams IO) (resultErr error) {
	if len(args) == 0 || (args[0] != "create" && args[0] != "restore" && args[0] != "verify") {
		return backupUsage()
	}
	operation := args[0]
	flags := flag.NewFlagSet("backup "+operation, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	directory := flags.String("directory", "", "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *directory == "" {
		return backupUsage()
	}
	if operation == "verify" {
		manifest, err := backup.Verify(*directory)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(streams.stdout(), "backup verified: PostgreSQL %d, %d files, created %s\n", manifest.PostgreSQLMajor, len(manifest.Files), manifest.CreatedAt.Format("2006-01-02T15:04:05Z"))
		return err
	}
	options, err := config.LoadEnv(env)
	if err != nil {
		return invalidConfiguration(err)
	}
	options, err = pgbase.ResolveActiveRestoreTarget(options)
	if err != nil {
		return invalidConfiguration(err)
	}
	options.Logger = observability.NewJSONLogger(streams.stderr())
	files := ""
	if options.Files.Driver != "" {
		if options.Files.Driver != "local" {
			return configurationError{err: errors.New("backup supports only local file storage"), message: "backup supports only local file storage"}
		}
		files = options.Files.LocalDirectory
	}
	gate, err := database.TryBackupGate(ctx, options.DatabaseURL, true, options.AllowInsecureDatabase)
	if errors.Is(err, database.ErrBackupGateBusy) {
		return operationError(options.Logger, "acquire exclusive backup gate", err)
	}
	if err != nil {
		return operationError(options.Logger, "connect to PostgreSQL", err)
	}
	defer func() { resultErr = errors.Join(resultErr, gate.Close(context.Background())) }()
	if err := validateBackupStorage(ctx, gate, operation == "create", files); err != nil {
		return operationError(options.Logger, operation+" backup", err)
	}
	err = runMonitoredBackup(ctx, gate, func(operationContext context.Context) error {
		if operation == "create" {
			return backup.Create(operationContext, *directory, options.DatabaseURL, files)
		}
		return backup.Restore(operationContext, *directory, options.DatabaseURL, files)
	})
	if err != nil {
		return operationError(options.Logger, operation+" backup", err)
	}
	_, err = fmt.Fprintf(streams.stdout(), "backup %s complete: %s\n", operation, *directory)
	return err
}

var errBackupFilesUnconfigured = errors.New("database uses local file storage; set PGBASE_FILES_DRIVER=local and PGBASE_FILES_LOCAL_DIRECTORY to include the stored files")

// validateBackupStorage rejects persisted non-local file storage. When
// creating without a configured local file directory, it also refuses a
// database whose files live in local storage, so a database-only archive is
// never reported as a complete backup.
func validateBackupStorage(ctx context.Context, connection interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, create bool, filesDirectory string) error {
	var driver string
	err := connection.QueryRow(ctx, `select driver from pgbase_meta.file_storage_settings where singleton`).Scan(&driver)
	if errors.Is(err, pgx.ErrNoRows) || missingRelation(err) {
		// Older databases use the startup file-storage configuration; the
		// settings row exists only once a server ran with file storage.
		if !create || filesDirectory != "" {
			return nil
		}
		var stored bool
		err = connection.QueryRow(ctx, `select exists(select 1 from pgbase_meta.record_files)`).Scan(&stored)
		if missingRelation(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if stored {
			return errBackupFilesUnconfigured
		}
		return nil
	}
	if err != nil {
		return err
	}
	if driver != "local" {
		return errors.New("backup supports only local file storage")
	}
	if create && filesDirectory == "" {
		return errBackupFilesUnconfigured
	}
	return nil
}

func missingRelation(err error) bool {
	var postgresError *pgconn.PgError
	return errors.As(err, &postgresError) && (postgresError.Code == "42P01" || postgresError.Code == "3F000")
}

type gateMonitor interface{ Run(context.Context) error }

func runMonitoredBackup(ctx context.Context, gate gateMonitor, operation func(context.Context) error) error {
	operationContext, cancelOperation := context.WithCancelCause(ctx)
	gateResult := make(chan error, 1)
	go func() {
		err := gate.Run(operationContext)
		gateResult <- err
		if err != nil && !errors.Is(err, context.Canceled) {
			cancelOperation(err)
		}
	}()
	err := operation(operationContext)
	cancelOperation(context.Canceled)
	gateErr := <-gateResult
	if cause := context.Cause(operationContext); cause != nil && !errors.Is(cause, context.Canceled) {
		err = errors.Join(err, cause)
	} else if gateErr != nil && !errors.Is(gateErr, context.Canceled) {
		err = errors.Join(err, gateErr)
	}
	return err
}

func backupUsage() error {
	return configurationError{err: errors.New("invalid backup usage"), message: "usage: pgbase backup <create|restore|verify> --directory DIRECTORY"}
}
