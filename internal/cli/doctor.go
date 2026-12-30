package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	goruntime "runtime"

	"github.com/yakisoba0728/PgBase/internal/doctor"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/pgbase"
)

func runDoctor(ctx context.Context, args []string, env environment, streams IO) error {
	flags := commandFlags("doctor")
	jsonOutput := flags.Bool("json", false, "")
	if !parseFlagsOnly(flags, args) {
		return configurationError{err: errors.New("invalid doctor usage"), message: "usage: pgbase doctor [--json]"}
	}
	stdout := streams.stdout()
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		if rejectedBeforeConnecting(err) {
			message := "pgBase configuration is invalid"
			var configErr configurationError
			if errors.As(err, &configErr) && configErr.detail != "" {
				message += ": " + configErr.detail
			}
			return emitDoctorFailure(stdout, *jsonOutput, "configuration_invalid", message, err)
		}
		return emitDoctorFailure(stdout, *jsonOutput, "database_unreachable", "PostgreSQL is unreachable", err)
	}
	defer runtime.Close()

	report, err := doctor.Run(ctx, runtime.pool, migrate.New(runtime.pool, runtime.logger))
	appendDoctorWarnings(ctx, runtime, &report)
	if err != nil {
		report.MarkIncomplete()
	}
	if writeErr := writeDoctorReport(stdout, *jsonOutput, report); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return operationError(runtime.logger, "run diagnostics", err)
	}
	if !report.OK {
		return errors.New("diagnostic findings")
	}
	return nil
}

// Warnings are advisory. Keep any partial findings in collection order and
// log failures without changing report.OK or the command exit code.
func appendDoctorWarnings(ctx context.Context, runtime *databaseRuntime, report *doctor.Report) {
	appendWarnings := func(message string, findings []doctor.Finding, err error) {
		report.Findings = append(report.Findings, findings...)
		if err != nil {
			runtime.logger.WarnContext(ctx, message, "error", err)
		}
	}
	warnings, err := doctor.DeploymentWarnings(ctx, runtime.pool, seedBackupEndpoint(runtime.options))
	appendWarnings("deployment warnings could not be completed", warnings, err)
	report.Findings = append(report.Findings, doctor.PoolWarnings(runtime.pool.Stats().MaxConns, goruntime.GOMAXPROCS(0))...)
	warnings, err = doctor.RequestLogWarnings(ctx, runtime.pool, runtime.options.Operations.RequestLogMaximumRows)
	appendWarnings("request log warnings could not be completed", warnings, err)
	warnings, err = doctor.RealtimeOutboxWarnings(ctx, runtime.pool, runtime.options.Operations.RealtimeOutboxRetention)
	appendWarnings("realtime outbox warnings could not be completed", warnings, err)
}

// seedBackupEndpoint is the S3 endpoint the environment would seed into the
// backup storage settings: only when managed backups are enabled with an S3
// bucket, mirroring how serve chooses the initial backup driver.
func seedBackupEndpoint(options pgbase.Options) string {
	if options.Backups.Directory == "" || options.Backups.S3.Bucket == "" {
		return ""
	}
	return options.Backups.S3.Endpoint
}

func emitDoctorFailure(stdout io.Writer, jsonOutput bool, code, message string, operationErr error) error {
	report := doctor.Report{OK: false, Findings: []doctor.Finding{{Severity: "error", Code: code, Message: message}}}
	if err := writeDoctorReport(stdout, jsonOutput, report); err != nil {
		return err
	}
	return operationErr
}

func writeDoctorReport(stdout io.Writer, jsonOutput bool, report doctor.Report) error {
	if jsonOutput {
		return json.NewEncoder(stdout).Encode(report)
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintf(stdout, "%s %s: %s\n", finding.Severity, finding.Code, finding.Message); err != nil {
			return err
		}
	}
	return nil
}
