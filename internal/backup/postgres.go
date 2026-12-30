package backup

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var versionPattern = regexp.MustCompile(`(?:PostgreSQL\)?\s+)(\d+)\.`)

type postgresCommand struct {
	env     []string
	cleanup func()
}

func commandEnvironment(databaseURL string) (postgresCommand, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.User == nil || parsed.Fragment != "" {
		return postgresCommand{}, errors.New("invalid PostgreSQL URL")
	}
	identityParameters := map[string]bool{"host": true, "hostaddr": true, "port": true, "user": true, "password": true, "dbname": true, "database": true, "service": true, "servicefile": true}
	query := parsed.Query()
	for key := range query {
		if identityParameters[strings.ToLower(key)] {
			return postgresCommand{}, errors.New("backup PostgreSQL URL must keep connection identity in its authority and path")
		}
	}
	host := parsed.Hostname()
	if host == "" {
		return postgresCommand{}, errors.New("invalid PostgreSQL URL")
	}
	port := 5432
	if raw := parsed.Port(); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 1 || value > 65535 {
			return postgresCommand{}, errors.New("invalid PostgreSQL URL")
		}
		port = value
	}
	database := strings.TrimPrefix(parsed.EscapedPath(), "/")
	database, err = url.PathUnescape(database)
	if err != nil || database == "" {
		return postgresCommand{}, errors.New("invalid PostgreSQL URL")
	}
	user := parsed.User.Username()
	password, _ := parsed.User.Password()
	if user == "" {
		return postgresCommand{}, errors.New("invalid PostgreSQL URL")
	}
	dir, err := os.MkdirTemp("", "pgbase-pgpass-")
	if err != nil {
		return postgresCommand{}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	escape := func(value string) string { return strings.NewReplacer("\\", "\\\\", ":", "\\:").Replace(value) }
	line := strings.Join([]string{escape(host), strconv.Itoa(port), escape(database), escape(user), escape(password)}, ":") + "\n"
	passfile := filepath.Join(dir, "pass")
	if err = os.WriteFile(passfile, []byte(line), 0600); err != nil {
		cleanup()
		return postgresCommand{}, err
	}
	replacements := map[string]string{"PGHOST": host, "PGPORT": strconv.Itoa(port), "PGDATABASE": database, "PGUSER": user, "PGPASSFILE": passfile}
	if mode := query.Get("sslmode"); mode != "" {
		replacements["PGSSLMODE"] = mode
	}
	for parameter, environment := range map[string]string{"sslrootcert": "PGSSLROOTCERT", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY", "sslcrl": "PGSSLCRL"} {
		if value := query.Get(parameter); value != "" {
			replacements[environment] = value
		}
	}
	if mode := replacements["PGSSLMODE"]; (mode == "verify-ca" || mode == "verify-full") && replacements["PGSSLROOTCERT"] == "" {
		if root := defaultSSLRootCert(mode); root != "" {
			replacements["PGSSLROOTCERT"] = root
		}
	}
	inherited := os.Environ()
	env := make([]string, 0, len(inherited)+len(replacements))
	for _, item := range inherited {
		key, _, _ := strings.Cut(item, "=")
		// Windows preserves the original spelling but looks up environment
		// variables without regard to case, including libpq's PG* options.
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if !strings.HasPrefix(key, "PG") {
			env = append(env, item)
		}
	}
	for key, value := range replacements {
		env = append(env, key+"="+value)
	}
	return postgresCommand{env: env, cleanup: cleanup}, nil
}

// defaultSSLRootCert mirrors pgx's trust-root resolution for a verifying
// sslmode without sslrootcert, so pg_dump/pg_restore trust the same roots as
// serve: an inherited PGSSLROOTCERT, then the platform's default root.crt
// (left for libpq to find itself), then the system store. libpq 16+ understands
// "system"; the runtime image points it at the Go TLS bundle via SSL_CERT_FILE.
// libpq accepts "system" only with verify-full and rejects it for verify-ca
// ("weak sslmode ... may not be used with sslrootcert=system"), so verify-ca
// never falls back to it and keeps libpq's default.
func defaultSSLRootCert(mode string) string {
	if inherited := os.Getenv("PGSSLROOTCERT"); inherited != "" {
		return inherited
	}
	if mode != "verify-full" {
		return ""
	}
	var certDir string
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			certDir = filepath.Join(appData, "postgresql")
		}
	} else if home, err := os.UserHomeDir(); err == nil {
		certDir = filepath.Join(home, ".postgresql")
	}
	if certDir != "" {
		if _, err := os.Stat(filepath.Join(certDir, "root.crt")); err == nil {
			return ""
		}
	}
	return "system"
}

// The stock image bundles exact-major clients outside native PostgreSQL paths.
// Native installations without that layout continue using their existing PATH.
func postgresTool(name string, major int) string {
	path := filepath.Join("/opt/pgbase/postgresql", strconv.Itoa(major), "bin", name)
	if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
		return path
	}
	return name
}

func toolMajor(ctx context.Context, name string) (int, error) {
	output, err := exec.CommandContext(ctx, name, "--version").Output()
	if err != nil {
		return 0, fmt.Errorf("%s unavailable: %w", name, err)
	}
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return 0, fmt.Errorf("unrecognized %s version", name)
	}
	return strconv.Atoi(string(match[1]))
}

// Parse through pgxpool so application pool options are not sent to PostgreSQL
// as session settings by these short-lived inspection connections.
func connectDatabase(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, config.ConnConfig)
}

func serverState(ctx context.Context, databaseURL string) (major int, idle bool, err error) {
	conn, err := connectDatabase(ctx, databaseURL)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, conn.Close(context.Background())) }()
	var version, others int
	err = conn.QueryRow(ctx, `select current_setting('server_version_num')::integer,(select count(*) from pg_stat_activity where datname=current_database() and pid<>pg_backend_pid() and backend_type='client backend' and application_name<>'pgbase-backup-gate')`).Scan(&version, &others)
	return version / 10000, others == 0, err
}

func databaseEmpty(ctx context.Context, databaseURL string) (empty bool, resultErr error) {
	conn, err := connectDatabase(ctx, databaseURL)
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, conn.Close(context.Background())) }()
	resultErr = conn.QueryRow(ctx, `select not exists(select 1 from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname not in ('pg_catalog','information_schema') and n.nspname not like 'pg_toast%' and c.relkind in ('r','p','v','m','S','f'))`).Scan(&empty)
	return empty, resultErr
}

func run(ctx context.Context, name string, args, env []string) error {
	command := exec.CommandContext(ctx, name, args...)
	command.Env = env
	var stderr strings.Builder
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s failed: %s", name, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func checkedDumpTool(ctx context.Context, serverMajor int) (string, error) {
	tool := postgresTool("pg_dump", serverMajor)
	major, err := toolMajor(ctx, tool)
	if err != nil {
		return "", err
	}
	if major != serverMajor {
		return "", fmt.Errorf("pg_dump major %d does not match PostgreSQL major %d", major, serverMajor)
	}
	return tool, nil
}

// Both snapshot modes dump the same schemas and installed extensions.
func runDump(ctx context.Context, tool, path, snapshot string, env []string) error {
	args := []string{"--format=custom", "--no-owner", "--no-acl", "--schema=pgbase_meta", "--schema=app", "--schema=pgbase_relation", "--extension=*"}
	if snapshot != "" {
		args = append(args, "--snapshot", snapshot)
	}
	return run(ctx, tool, append(args, "--file", path), env)
}
