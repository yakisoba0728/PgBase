// Package cli provides command dispatch for the pgbase executable.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/observability"
)

type environment = func(string) (string, bool)

// command handles one pgbase subcommand. Returning a configurationError makes
// the invocation exit 2; any other error exits 1 with a redacted diagnostic.
type command func(context.Context, []string, environment, IO) error

// Execute runs one pgbase command line and returns its process exit code. It is
// the whole external interface of this package: the command set, the database
// bootstrap and the terminal adapter are all private, so nothing outside can
// substitute a handler or repoint standard input.
func Execute(ctx context.Context, args []string, env environment, streams IO) int {
	return execute(ctx, args, env, streams, productionCommands())
}

// commandTable is the closed set of subcommands one invocation may dispatch.
// It is built per invocation rather than kept in a package variable so no test
// or caller can leave a substituted handler behind.
type commandTable map[string]command

func productionCommands() commandTable {
	return commandTable{
		"serve":        runServe,
		"migrate":      runMigrate,
		"migration":    runUserMigration,
		"admin":        runAdmin,
		"doctor":       runDoctor,
		"schema":       runSchema,
		"schema-index": runSchemaIndex,
		"membership":   runMembership,
		"healthcheck":  runHealthcheck,
		"backup":       runBackup,
		"js":           runJavaScript,
		"version":      runVersion,
		"update":       runUpdate,
	}
}

func execute(ctx context.Context, args []string, env environment, streams IO, commands commandTable) int {
	stderr := streams.stderr()
	if len(args) == 0 {
		return usageExitCode(stderr)
	}
	handler, known := commands[args[0]]
	if !known {
		if _, err := fmt.Fprintf(stderr, "pgbase: unknown command %q\n", args[0]); err != nil {
			return 1
		}
		return usageExitCode(stderr)
	}
	if err := handler(ctx, args[1:], env, streams); err != nil {
		return reportCommandFailure(streams, err)
	}
	return 0
}

func usageExitCode(stderr io.Writer) int {
	if err := printUsage(stderr); err != nil {
		return 1
	}
	return 2
}

func reportCommandFailure(streams IO, err error) int {
	var configErr configurationError
	if errors.As(err, &configErr) {
		message := configErr.message
		if message == "" {
			message = "invalid configuration"
		}
		if _, writeErr := fmt.Fprintf(streams.stderr(), "pgbase: %s\n", message); writeErr != nil {
			return 1
		}
		return 2
	}
	var updateErr updateOperationalError
	if errors.As(err, &updateErr) {
		_ = updateErr.writeJSON(streams.stdout())
	} else {
		_, _ = fmt.Fprintln(streams.stderr(), "pgbase: command failed")
	}
	return 1
}

type configurationError struct {
	err     error
	message string
	// detail is the redacted cause of a rejected environment, also reported
	// by doctor's configuration_invalid finding.
	detail string
}

// invalidConfiguration reports a rejected PGBASE_* environment with its cause.
// Configuration errors name the variable rather than echo secret values, and
// Redact still strips any DSN credential a nested parser might repeat.
func invalidConfiguration(err error) configurationError {
	detail := observability.Redact(err.Error())
	// A leading variable name such as PGBASE_TOKEN_SECRET is not a value; keep
	// it out of the "key: value" redaction so the rejection stays readable.
	if name, rest, found := strings.Cut(err.Error(), ": "); found && environmentVariableName.MatchString(name) {
		detail = name + ": " + observability.Redact(rest)
	}
	return configurationError{err: err, message: "invalid configuration: " + detail, detail: detail}
}

var environmentVariableName = regexp.MustCompile(`^PGBASE_[A-Z0-9_]+$`)

func (e configurationError) Error() string { return e.err.Error() }

func (e configurationError) Unwrap() error { return e.err }

func printUsage(stderr io.Writer) error {
	_, err := fmt.Fprintln(stderr, "usage: pgbase <serve, migrate, migration, admin, doctor, schema, schema-index, membership, backup, js, version, update> [arguments]")
	return err
}

// Command flags must not print raw arguments or parser diagnostics. The
// dispatcher supplies the command's usage text and process exit code.
func commandFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

func parseFlagsOnly(flags *flag.FlagSet, args []string) bool {
	return flags.Parse(args) == nil && flags.NArg() == 0
}
