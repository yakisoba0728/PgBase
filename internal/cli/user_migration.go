package cli

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/durablefile"
	"github.com/yakisoba0728/PgBase/internal/usermigrate"
	"github.com/yakisoba0728/PgBase/pgbase"
)

const userMigrationUsage = "usage: pgbase migration create NAME [DIRECTORY] | pgbase migration snapshot FILE | pgbase migration diff NAME BEFORE AFTER [DIRECTORY] | pgbase migration <history|history-sync ID|history-cleanup [--dry-run]|auto-status|recover|list|up|down [COUNT]> [--js-dir DIR]"

func runUserMigration(ctx context.Context, args []string, env environment, streams IO) error {
	if len(args) >= 1 && args[0] == "create" {
		if len(args) < 2 || len(args) > 3 {
			return configurationError{err: errors.New("invalid user migration create usage"), message: userMigrationUsage}
		}
		directory := "migrations"
		if len(args) == 3 {
			directory = filepath.Clean(args[2])
		}
		path, err := usermigrate.Generate(directory, args[1], time.Now())
		if err != nil {
			return configurationError{err: err, message: userMigrationUsage}
		}
		_, err = fmt.Fprintln(streams.stdout(), path)
		return err
	}
	if len(args) >= 1 && args[0] == "diff" {
		if len(args) < 4 || len(args) > 5 {
			return configurationError{err: errors.New("invalid user migration diff usage"), message: userMigrationUsage}
		}
		before, err := readMigrationDiffInput(args[2], "before", streams.stdout())
		if err != nil {
			return err
		}
		after, err := readMigrationDiffInput(args[3], "after", streams.stdout())
		if err != nil {
			return err
		}
		directory := "migrations"
		if len(args) == 5 {
			directory = filepath.Clean(args[4])
		}
		generated, path, err := usermigrate.GenerateFromSnapshots(directory, "migrations", args[1], time.Now(), before, after)
		if err != nil {
			return configurationError{err: err, message: "generate migration from snapshots"}
		}
		if _, err := fmt.Fprintln(streams.stdout(), path); err != nil {
			return err
		}
		for _, warning := range generated.Impact.DataLoss {
			if _, err := fmt.Fprintln(streams.stderr(), "data-loss:", warning); err != nil {
				return err
			}
		}
		for _, reason := range generated.Impact.Irreversible {
			if _, err := fmt.Fprintln(streams.stderr(), "irreversible-down:", reason); err != nil {
				return err
			}
		}
		return nil
	}
	if len(args) == 0 {
		return configurationError{err: errors.New("invalid user migration usage"), message: userMigrationUsage}
	}
	var javaScriptDirectory string
	args, javaScriptDirectory, err := parseUserMigrationJavaScriptDirectory(args)
	if err != nil {
		return configurationError{err: err, message: userMigrationUsage}
	}
	if args[0] == "snapshot" && len(args) != 2 || args[0] == "history-sync" && len(args) != 2 || args[0] == "history-cleanup" && (len(args) > 2 || len(args) == 2 && args[1] != "--dry-run") || args[0] == "down" && (len(args) < 1 || len(args) > 2) ||
		args[0] != "down" && args[0] != "snapshot" && args[0] != "history-sync" && args[0] != "history-cleanup" && (len(args) != 1 || args[0] != "list" && args[0] != "up" && args[0] != "down" && args[0] != "history" && args[0] != "auto-status" && args[0] != "recover") {
		return configurationError{err: errors.New("invalid user migration usage"), message: userMigrationUsage}
	}
	javaScriptOptions, err := preflightUserMigrationJavaScript(ctx, env, javaScriptDirectory)
	if err != nil {
		return configurationError{err: err, message: "JavaScript bundle is invalid: " + err.Error()}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	options := runtime.options
	runtime.Close()
	if javaScriptOptions != nil {
		options.JavaScript = javaScriptOptions
	}
	app, err := pgbase.New(ctx, options)
	if err != nil {
		return operationError(options.Logger, "open PgBase application for user migrations", err)
	}
	defer func() { _ = app.Close(context.Background()) }()
	if args[0] == "snapshot" {
		snapshot, err := app.UserMigrationSnapshot(ctx)
		if err != nil {
			return operationError(options.Logger, "snapshot collection schema", err)
		}
		if args[1] == "-" {
			_, err = streams.stdout().Write(append(snapshot, '\n'))
			return err
		}
		if err := durablefile.WriteExclusive(filepath.Clean(args[1]), 0o644, func(file *os.File) error {
			_, err := file.Write(append(snapshot, '\n'))
			return err
		}, func(stage string, err error) error {
			if stage == "create" {
				return configurationError{err: err, message: "create migration snapshot"}
			}
			return operationError(options.Logger, "write migration snapshot", err)
		}); err != nil {
			return err
		}
		_, err = fmt.Fprintln(streams.stdout(), filepath.Clean(args[1]))
		return err
	}
	if args[0] == "auto-status" {
		statuses, err := app.UserMigrationSourceStatus(ctx)
		if err != nil {
			return operationError(options.Logger, "read automatic user migration source status", err)
		}
		for _, status := range statuses {
			if _, err := fmt.Fprintf(streams.stdout(), "%s %s attempts=%d file=%s\n", status.Status, status.MigrationID, status.Attempts, status.Filename); err != nil {
				return err
			}
		}
		return nil
	}
	if args[0] == "recover" {
		if err := app.RecoverUserMigrationSources(ctx); err != nil {
			return operationError(options.Logger, "recover automatic user migration sources", err)
		}
		_, err := fmt.Fprintln(streams.stdout(), "automatic user migration source recovery complete")
		return err
	}
	manifest := pgbase.RegisteredUserMigrations()
	javaScriptMigrations, err := app.JavaScriptMigrations()
	if err != nil {
		return operationError(options.Logger, "load JavaScript user migrations", err)
	}
	manifest = append(manifest, javaScriptMigrations...)
	if len(manifest) == 0 && args[0] != "history" && args[0] != "history-cleanup" {
		return configurationError{err: errors.New("no user migrations are compiled into this executable"), message: "no user migrations are compiled into this executable"}
	}
	runner, err := pgbase.NewUserMigrationRunner(app, manifest)
	if err != nil {
		return operationError(options.Logger, "validate user migration manifest", err)
	}
	switch args[0] {
	case "up":
		results, err := runner.Up(ctx)
		if err != nil {
			return operationError(options.Logger, "apply user migrations", err)
		}
		for _, result := range results {
			if _, err := fmt.Fprintf(streams.stdout(), "up %s %s\n", result.Migration.ID, hex.EncodeToString(result.Migration.Revision[:])); err != nil {
				return err
			}
		}
	case "down":
		count := 1
		if len(args) == 2 {
			count, err = strconv.Atoi(args[1])
			if err != nil || count == 0 {
				return configurationError{err: errors.New("down count must be a non-zero integer"), message: userMigrationUsage}
			}
		}
		results, err := runner.DownN(ctx, count)
		for _, result := range results {
			if _, writeErr := fmt.Fprintf(streams.stdout(), "down %s %s\n", result.Migration.ID, hex.EncodeToString(result.Migration.Revision[:])); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			return operationError(options.Logger, "revert user migrations", err)
		}
		if len(results) == 0 {
			return operationError(options.Logger, "revert user migrations", errors.New("no applied user migration to revert"))
		}
	case "list":
		entries, err := runner.List(ctx)
		if err != nil {
			return operationError(options.Logger, "list user migrations", err)
		}
		for _, entry := range entries {
			state := "pending"
			if entry.Applied {
				state = "applied"
			}
			if _, err := fmt.Fprintf(streams.stdout(), "%s %s %s\n", state, entry.ID, hex.EncodeToString(entry.Revision[:])); err != nil {
				return err
			}
		}
	case "history":
		entries, err := runner.History(ctx)
		if err != nil {
			return operationError(options.Logger, "compare user migration source and history", err)
		}
		for _, entry := range entries {
			source, applied := "-", "-"
			if entry.SourceRevision != nil {
				source = hex.EncodeToString(entry.SourceRevision[:])
			}
			if len(entry.AppliedRevision) != 0 {
				applied = hex.EncodeToString(entry.AppliedRevision)
			}
			if _, err := fmt.Fprintf(streams.stdout(), "%s %s source=%s history=%s\n", entry.State, entry.ID, source, applied); err != nil {
				return err
			}
		}
	case "history-sync":
		entry, err := runner.HistorySync(ctx, args[1])
		if err != nil {
			return operationError(options.Logger, "synchronize user migration history", err)
		}
		_, err = fmt.Fprintf(streams.stdout(), "synced %s %s\n", entry.ID, hex.EncodeToString(entry.Revision[:]))
		return err
	case "history-cleanup":
		cleanup, err := runner.CleanupHistory(ctx, len(args) == 2)
		if err != nil {
			return operationError(options.Logger, "clean up retired user migration history", err)
		}
		for _, entry := range cleanup.Entries {
			if _, err := fmt.Fprintf(streams.stdout(), "%s %s history=%s\n", map[bool]string{true: "would-remove", false: "removed"}[cleanup.DryRun], entry.ID, hex.EncodeToString(entry.AppliedRevision)); err != nil {
				return err
			}
		}
	}
	return nil
}

func preflightUserMigrationJavaScript(ctx context.Context, env environment, directory string) (*pgbase.JavaScriptOptions, error) {
	options, err := config.LoadJavaScriptEnv(javaScriptEnvironment(env, directory))
	if err != nil || options == nil {
		return options, err
	}
	if _, err := pgbase.ValidateJavaScript(ctx, *options); err != nil {
		return nil, err
	}
	return options, nil
}

func readMigrationDiffInput(name, role string, stdout io.Writer) ([]byte, error) {
	message := "read " + role + " migration snapshot"
	file, err := os.Open(name)
	if err != nil {
		return nil, configurationError{err: err, message: message}
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, configurationError{err: err, message: message}
	}
	if streamMatchesFile(stdout, info) {
		err := errors.New("migration diff output must not be redirected into an input snapshot")
		return nil, configurationError{err: err, message: err.Error()}
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, configurationError{err: err, message: message}
	}
	data, err := utf8JSONInput(raw)
	if err != nil {
		return nil, configurationError{err: err, message: role + " migration snapshot must be UTF-8"}
	}
	return data, nil
}

func parseUserMigrationJavaScriptDirectory(args []string) ([]string, string, error) {
	if len(args) <= 1 {
		return args, "", nil
	}
	result := []string{args[0]}
	directory := ""
	for index := 1; index < len(args); index++ {
		if args[index] != "--js-dir" {
			result = append(result, args[index])
			continue
		}
		if directory != "" || index+1 >= len(args) || args[index+1] == "" {
			return nil, "", errors.New("invalid --js-dir")
		}
		directory = args[index+1]
		index++
	}
	return result, directory, nil
}
