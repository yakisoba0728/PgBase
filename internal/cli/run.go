// Package cli provides command dispatch for the pgbase executable.
package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/doctor"
	"github.com/yakisoba0728/PgBase/internal/mailer"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/selfupdate"
	"github.com/yakisoba0728/PgBase/pgbase"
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
		if err := printUsage(stderr); err != nil {
			return 1
		}
		return 2
	}

	name := args[0]
	handler, known := commands[name]
	if !known {
		if _, err := fmt.Fprintf(stderr, "pgbase: unknown command %q\n", name); err != nil {
			return 1
		}
		if err := printUsage(stderr); err != nil {
			return 1
		}
		return 2
	}
	if err := handler(ctx, args[1:], env, streams); err != nil {
		var configErr configurationError
		if errors.As(err, &configErr) {
			message := configErr.message
			if message == "" {
				message = "invalid configuration"
			}
			if _, writeErr := fmt.Fprintf(stderr, "pgbase: %s\n", message); writeErr != nil {
				return 1
			}
			return 2
		}
		var updateErr updateOperationalError
		if errors.As(err, &updateErr) {
			if encodeErr := json.NewEncoder(streams.stdout()).Encode(map[string]any{
				"schemaVersion": updateJSONSchemaVersion,
				"error": map[string]string{
					"code":    updateErr.Error(),
					"message": "update command failed",
				},
			}); encodeErr != nil {
				return 1
			}
			return 1
		}
		if _, writeErr := fmt.Fprintln(stderr, "pgbase: command failed"); writeErr != nil {
			return 1
		}
		return 1
	}
	return 0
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

func runHealthcheck(ctx context.Context, args []string, _ environment, _ IO) error {
	flags := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	endpoint := flags.String("url", "", "")
	timeout := flags.Duration("timeout", 2*time.Second, "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *endpoint == "" {
		return configurationError{err: errors.New("invalid healthcheck usage"), message: "usage: pgbase healthcheck --url URL [--timeout DURATION]"}
	}
	parsed, err := url.Parse(*endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" || parsed.Fragment != "" {
		return configurationError{err: errors.New("invalid healthcheck URL"), message: "invalid healthcheck URL"}
	}
	if *timeout <= 0 {
		return configurationError{err: errors.New("invalid healthcheck timeout"), message: "invalid healthcheck timeout"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return configurationError{err: errors.New("invalid healthcheck URL"), message: "invalid healthcheck URL"}
	}
	client := &http.Client{
		Timeout: *timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("healthcheck request failed: %w", err)
	}
	statusCode := response.StatusCode
	if err := response.Body.Close(); err != nil {
		return fmt.Errorf("close healthcheck response: %w", err)
	}
	if statusCode != http.StatusOK {
		return fmt.Errorf("healthcheck returned HTTP %d", statusCode)
	}
	return nil
}

func runServe(ctx context.Context, args []string, env environment, streams IO) (runErr error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	publicDir := flags.String("public-dir", "", "")
	publicSPAFallback := flags.Bool("public-spa-fallback", false, "")
	javaScriptDirectory := flags.String("js-dir", "", "")
	encryptionEnv := flags.String("encryption-env", "", "")
	httpsAddress := flags.String("https-address", "", "")
	httpsCert := flags.String("https-cert", "", "")
	httpsKey := flags.String("https-key", "", "")
	acmeHosts := flags.String("acme-hosts", "", "")
	acmeCache := flags.String("acme-cache-dir", "", "")
	acmeHTTP := flags.String("acme-http-address", "", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return configurationError{err: errors.New("invalid serve usage"), message: "usage: pgbase serve [--public-dir DIR] [--public-spa-fallback] [--js-dir DIR] [--encryption-env NAME] [--https-address ADDR --https-cert FILE --https-key FILE | --https-address ADDR --acme-hosts HOSTS --acme-cache-dir DIR --acme-http-address ADDR]"}
	}
	env = javaScriptEnvironment(env, *javaScriptDirectory)
	var options pgbase.Options
	var err error
	encryptionEnvSet := false
	flags.Visit(func(item *flag.Flag) { encryptionEnvSet = encryptionEnvSet || item.Name == "encryption-env" })
	if encryptionEnvSet {
		options, err = config.LoadEnvWithRuntimeSettingsEncryptionEnv(env, *encryptionEnv)
	} else {
		options, err = config.LoadEnv(env)
	}
	if err != nil {
		return invalidConfiguration(err)
	}
	flags.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "public-dir":
			options.PublicDir = *publicDir
		case "public-spa-fallback":
			options.PublicSPAFallback = *publicSPAFallback
		case "js-dir":
			if options.JavaScript == nil {
				options.JavaScript = &pgbase.JavaScriptOptions{}
			}
			options.JavaScript.Directory = *javaScriptDirectory
		case "https-address", "https-cert", "https-key", "acme-hosts", "acme-cache-dir", "acme-http-address":
			if options.TLS == nil {
				options.TLS = &pgbase.TLSOptions{}
			}
			switch item.Name {
			case "https-address":
				options.TLS.Address = *httpsAddress
			case "https-cert":
				options.TLS.CertificateFile = *httpsCert
			case "https-key":
				options.TLS.KeyFile = *httpsKey
			case "acme-cache-dir":
				options.TLS.ACMECacheDirectory = *acmeCache
			case "acme-http-address":
				options.TLS.HTTPChallengeAddress = *acmeHTTP
			case "acme-hosts":
				options.TLS.ACMEHosts = nil
				if *acmeHosts != "" {
					options.TLS.ACMEHosts = strings.Split(*acmeHosts, ",")
				}
			}
		}
	})
	options.Logger = observability.NewJSONLogger(streams.stderr())
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate pgbase executable: %w", err)
	}
	serveLock, err := selfupdate.AcquireServeLock(executable)
	if err != nil {
		return fmt.Errorf("lock pgbase executable: %w", err)
	}
	defer func() {
		if err := serveLock.Close(); err != nil && runErr == nil {
			runErr = fmt.Errorf("unlock pgbase executable: %w", err)
		}
	}()
	if options.Backups.Directory != "" {
		return pgbase.RunManaged(ctx, options)
	}
	app, err := pgbase.New(ctx, options)
	if err != nil {
		options.Logger.Error("construct pgbase application", "error", err)
		return fmt.Errorf("construct pgbase application: %w", err)
	}
	if err := app.Run(ctx); err != nil {
		options.Logger.Error("run pgbase application", "error", err)
		return fmt.Errorf("run pgbase application: %w", err)
	}
	return nil
}

func runAdmin(ctx context.Context, args []string, env environment, streams IO) error {
	if len(args) == 0 {
		return configurationError{err: errors.New("invalid admin usage"), message: adminUsage}
	}
	operation := args[0]
	if operation == "otp" || operation == "ip" {
		return runAdminPolicy(ctx, operation, args[1:], env, streams)
	}
	if operation != "create" && operation != "reset-password" && operation != "upsert" && operation != "update" && operation != "delete" {
		return configurationError{err: errors.New("invalid admin usage"), message: adminUsage}
	}
	usage := "usage: pgbase admin " + operation + " --email EMAIL"
	passwordOperation := operation != "delete"
	if passwordOperation {
		usage += " [--password-stdin]"
	}
	flags := flag.NewFlagSet("admin "+operation, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	email := flags.String("email", "", "")
	passwordFromStdin := flags.Bool("password-stdin", false, "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *email == "" {
		return configurationError{err: errors.New("invalid admin usage"), message: usage}
	}
	if _, err := adminauth.NormalizeEmail(*email); err != nil {
		return configurationError{err: err, message: "invalid administrator email"}
	}
	password := ""
	if passwordOperation {
		var err error
		password, err = readAdministratorPassword(ctx, streams, *passwordFromStdin)
		if err != nil {
			return err
		}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()

	service := adminauth.NewService(runtime.pool, adminauth.NewArgon2idPasswords(), runtime.options.TokenSecret,
		runtime.options.SetupToken, runtime.options.AdminSessionTTL, nil)
	var administrator adminauth.Administrator
	operationMessage := "create administrator"
	switch operation {
	case "create":
		administrator, err = service.CreateAdministrator(ctx, *email, password)
	case "reset-password":
		operationMessage = "reset administrator password"
		administrator, err = service.ResetAdministratorPassword(ctx, *email, password)
	case "upsert", "update":
		operationMessage = "upsert administrator"
		administrator, _, err = service.UpsertAdministrator(ctx, *email, password)
	case "delete":
		operationMessage = "delete administrator"
		err = service.DeleteAdministrator(ctx, *email)
	}
	if errors.Is(err, adminauth.ErrValidation) {
		return configurationError{err: err, message: "invalid administrator credentials"}
	}
	if err != nil {
		return operationError(runtime.logger, operationMessage, err)
	}
	message := "administrator created"
	switch operation {
	case "reset-password":
		message = "administrator password reset"
	case "upsert", "update":
		message = "administrator upserted"
	case "delete":
		_, err = fmt.Fprintf(streams.stdout(), "administrator deleted: %s\n", strings.ToLower(strings.TrimSpace(*email)))
		return err
	}
	_, err = fmt.Fprintf(streams.stdout(), "%s: %s\n", message, administrator.Email)
	return err
}

const adminUsage = "usage: pgbase admin <create|reset-password|upsert|update|delete|otp|ip> ..."

func runAdminPolicy(ctx context.Context, operation string, args []string, env environment, streams IO) error {
	if len(args) == 0 {
		return configurationError{err: errors.New("invalid admin policy usage"), message: adminUsage}
	}
	action := args[0]
	flags := flag.NewFlagSet("admin "+operation+" "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	email := flags.String("email", "", "")
	cidr := flags.String("cidr", "", "")
	secretStdin := flags.Bool("secret-stdin", false, "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *email == "" {
		return configurationError{err: errors.New("invalid admin policy usage"), message: adminUsage}
	}
	if _, err := adminauth.NormalizeEmail(*email); err != nil {
		return configurationError{err: err, message: "invalid administrator email"}
	}
	if operation == "otp" && action != "enable" && action != "disable" && action != "email" || operation == "ip" && action != "allow" && action != "deny" && action != "list" {
		return configurationError{err: errors.New("invalid admin policy action"), message: adminUsage}
	}
	if (operation == "otp" && action == "enable" && !*secretStdin) || (operation == "ip" && action != "list" && *cidr == "") {
		return configurationError{err: errors.New("invalid admin policy arguments"), message: adminUsage}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()
	service := adminauth.NewService(runtime.pool, adminauth.NewArgon2idPasswords(), runtime.options.TokenSecret, runtime.options.SetupToken, runtime.options.AdminSessionTTL, nil)
	if operation == "otp" {
		if action == "enable" {
			secret, readErr := readSecretLine(streams.stdin())
			if readErr != nil {
				return configurationError{err: readErr, message: "invalid administrator OTP secret"}
			}
			err = service.EnableTOTP(ctx, *email, secret)
		} else if action == "disable" {
			err = service.DisableTOTP(ctx, *email)
		} else {
			sender, senderErr := mailer.NewSMTP(mailer.SMTPConfig{Address: runtime.options.SMTP.Address, From: runtime.options.SMTP.From, Username: runtime.options.SMTP.Username, Password: runtime.options.SMTP.Password, ServerName: runtime.options.SMTP.ServerName, ImplicitTLS: runtime.options.SMTP.ImplicitTLS, AllowInsecure: runtime.options.SMTP.AllowInsecure, Timeout: runtime.options.SMTP.Timeout})
			if senderErr != nil {
				return configurationError{err: senderErr, message: "administrator email OTP requires SMTP configuration"}
			}
			if err = service.ConfigureEmailOTP(sender, 5*time.Minute); err == nil {
				var issued adminauth.EmailOTP
				issued, err = service.IssueEmailOTP(ctx, *email)
				if err == nil {
					_, err = fmt.Fprintf(streams.stdout(), "administrator email OTP created: %s\n├─ Id:    %s\n├─ Pass:  %s\n└─ Valid: %ds\n", strings.ToLower(strings.TrimSpace(*email)), issued.ID, issued.Code, int(time.Until(issued.ExpiresAt).Seconds()))
					return err
				}
			}
		}
	} else if action == "allow" {
		err = service.AllowIP(ctx, *email, *cidr)
	} else if action == "deny" {
		err = service.DenyIP(ctx, *email, *cidr)
	} else {
		var prefixes []string
		prefixes, err = service.ListIP(ctx, *email)
		if err == nil {
			for _, prefix := range prefixes {
				if _, writeErr := fmt.Fprintln(streams.stdout(), prefix); writeErr != nil {
					return writeErr
				}
			}
			return nil
		}
	}
	if errors.Is(err, adminauth.ErrValidation) {
		return configurationError{err: err, message: "invalid administrator policy"}
	}
	if err != nil {
		return operationError(runtime.logger, "update administrator policy", err)
	}
	_, err = fmt.Fprintf(streams.stdout(), "administrator policy updated: %s\n", strings.ToLower(strings.TrimSpace(*email)))
	return err
}

func readSecretLine(reader io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(reader, 513))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" || len(data) > 512 || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("invalid secret")
	}
	return value, nil
}

func runDoctor(ctx context.Context, args []string, env environment, streams IO) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	jsonOutput := flags.Bool("json", false, "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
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
	// Deployment warnings are advisory: they never change report.OK or the
	// exit code, and a failure to gather them is logged rather than turning a
	// sound diagnosis into a failed one.
	warnings, warningErr := doctor.DeploymentWarnings(ctx, runtime.pool, seedBackupEndpoint(runtime.options))
	report.Findings = append(report.Findings, warnings...)
	report.Findings = append(report.Findings, doctor.PoolWarnings(runtime.pool.Stats().MaxConns, goruntime.GOMAXPROCS(0))...)
	if warningErr != nil {
		runtime.logger.WarnContext(ctx, "deployment warnings could not be completed", "error", warningErr)
	}
	requestLogWarnings, requestLogErr := doctor.RequestLogWarnings(ctx, runtime.pool, runtime.options.Operations.RequestLogMaximumRows)
	report.Findings = append(report.Findings, requestLogWarnings...)
	if requestLogErr != nil {
		runtime.logger.WarnContext(ctx, "request log warnings could not be completed", "error", requestLogErr)
	}
	outboxWarnings, outboxErr := doctor.RealtimeOutboxWarnings(ctx, runtime.pool, runtime.options.Operations.RealtimeOutboxRetention)
	report.Findings = append(report.Findings, outboxWarnings...)
	if outboxErr != nil {
		runtime.logger.WarnContext(ctx, "realtime outbox warnings could not be completed", "error", outboxErr)
	}
	// A run that stopped early is still printed, because the findings gathered
	// before the failure are real. Appending the signal last marks the report as
	// truncated without reordering those findings, so an operator never reads a
	// partial report as the complete picture.
	if err != nil {
		report.Findings = append(report.Findings, doctor.Finding{Severity: "error", Code: "diagnostic_failed", Message: "Database diagnostics could not be completed"})
		report.OK = false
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

func runMigrate(ctx context.Context, args []string, env environment, streams IO) error {
	return runMigrateWithCatalogPreflight(ctx, args, env, streams, schema.PreflightCatalog)
}

func runMigrateWithCatalogPreflight(
	ctx context.Context,
	args []string,
	env environment,
	streams IO,
	preflight func(context.Context, *database.Pool, *schema.Cache) error,
) error {
	invocation, err := parseMigrateInvocation(args)
	if err != nil {
		return configurationError{err: err, message: migrateUsage}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()
	if err := runtime.pool.Ping(ctx); err != nil {
		return operationError(runtime.logger, "ping PostgreSQL pool", err)
	}

	stdout := streams.stdout()
	runner := migrate.New(runtime.pool, runtime.logger)
	if invocation.operation == "up" {
		catalogCache := &schema.Cache{}
		if err := preflight(ctx, runtime.pool, catalogCache); err != nil {
			return operationError(runtime.logger, "preflight schema catalog", err)
		}
		var exactReceipt *migrate.UpThroughReceipt
		if invocation.exact {
			receipt, err := runner.UpThrough(ctx, invocation.through)
			if err != nil {
				return operationError(runtime.logger, "apply exact-target system migration", err)
			}
			exactReceipt = &receipt
		} else if err := runner.Up(ctx); err != nil {
			return operationError(runtime.logger, "apply system migrations", err)
		}
		if err := preflight(ctx, runtime.pool, catalogCache); err != nil {
			return operationError(runtime.logger, "preflight schema catalog", err)
		}
		if exactReceipt != nil {
			if err := writeMigrationReceipt(stdout, *exactReceipt); err != nil {
				return operationError(runtime.logger, "write migration receipt", err)
			}
			return nil
		}
	}
	status, err := runner.Status(ctx)
	if err != nil {
		return operationError(runtime.logger, "read system migration status", err)
	}
	_, err = fmt.Fprintf(stdout, "system migrations: current=%d latest=%d dirty=%t\n", status.Current, status.Latest, status.Dirty)
	if err != nil {
		return operationError(runtime.logger, "write migration status", err)
	}
	return nil
}

type migrationReceiptJSON struct {
	ReceiptVersion int                        `json:"receiptVersion"`
	Target         migrationReceiptTarget     `json:"target"`
	Before         migrationReceiptCheckpoint `json:"before"`
	After          migrationReceiptCheckpoint `json:"after"`
}

type migrationReceiptTarget struct {
	Version  int64  `json:"version"`
	Checksum string `json:"checksum"`
}

type migrationReceiptCheckpoint struct {
	Version  int64   `json:"version"`
	Checksum *string `json:"checksum"`
	Dirty    bool    `json:"dirty"`
}

func writeMigrationReceipt(destination io.Writer, receipt migrate.UpThroughReceipt) error {
	afterChecksum := migrationChecksum(receipt.After)
	if afterChecksum == nil {
		return errors.New("exact-target receipt has no target checksum")
	}
	payload, err := json.Marshal(migrationReceiptJSON{
		ReceiptVersion: 1,
		Target: migrationReceiptTarget{
			Version:  receipt.Target,
			Checksum: *afterChecksum,
		},
		Before: migrationReceiptCheckpoint{
			Version:  receipt.Before.Version,
			Checksum: migrationChecksum(receipt.Before),
			Dirty:    receipt.Before.Dirty,
		},
		After: migrationReceiptCheckpoint{
			Version:  receipt.After.Version,
			Checksum: afterChecksum,
			Dirty:    receipt.After.Dirty,
		},
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	written, err := destination.Write(payload)
	if err == nil && written != len(payload) {
		err = io.ErrShortWrite
	}
	return err
}

func migrationChecksum(state migrate.HistoryState) *string {
	if state.Version == 0 {
		return nil
	}
	encoded := hex.EncodeToString(state.Checksum[:])
	return &encoded
}

const migrateUsage = "usage: pgbase migrate status | pgbase migrate up [--through VERSION]"

type migrateInvocation struct {
	operation string
	through   int64
	exact     bool
}

func parseMigrationTarget(raw string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, errors.New("migration target must be a positive integer")
	}
	return value, nil
}

func parseMigrateInvocation(args []string) (migrateInvocation, error) {
	if len(args) == 1 && args[0] == "status" {
		return migrateInvocation{operation: "status"}, nil
	}
	if len(args) == 1 && args[0] == "up" {
		return migrateInvocation{operation: "up"}, nil
	}
	var rawTarget string
	switch {
	case len(args) == 3 && args[0] == "up" && args[1] == "--through":
		rawTarget = args[2]
	case len(args) == 2 && args[0] == "up" && strings.HasPrefix(args[1], "--through="):
		rawTarget = strings.TrimPrefix(args[1], "--through=")
	default:
		return migrateInvocation{}, errors.New("invalid migrate usage")
	}
	through, err := parseMigrationTarget(rawTarget)
	if err != nil {
		return migrateInvocation{}, err
	}
	return migrateInvocation{operation: "up", through: through, exact: true}, nil
}
