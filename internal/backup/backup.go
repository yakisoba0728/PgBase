package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

const FormatVersion = 1
const maximumManifestBytes = 16 << 20

var versionPattern = regexp.MustCompile(`(?:PostgreSQL\)?\s+)(\d+)\.`)
var restoreCommitWitness = regexp.MustCompile(`(?m)^\d+; \d+ \d+ TABLE pgbase_meta schema_migrations `)

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}
type Manifest struct {
	Format          int       `json:"format"`
	CreatedAt       time.Time `json:"createdAt"`
	PostgreSQLMajor int       `json:"postgresqlMajor"`
	Database        File      `json:"database"`
	Files           []File    `json:"files"`
}

func checksum(ctx context.Context, path, name string) (result File, resultErr error) {
	f, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	return copyChecksum(ctx, io.Discard, f, name)
}

func copyChecksum(ctx context.Context, destination io.Writer, source io.Reader, name string) (File, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(destination, h), contextReader{ctx: ctx, reader: source})
	return File{Path: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, err
}

func cleanRelative(name string) (string, error) {
	if name == "" || name == "." || strings.HasPrefix(name, "/") || filepath.IsAbs(name) || strings.ContainsRune(name, '\\') {
		return "", errors.New("invalid backup path")
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.ToSlash(clean) != name {
		return "", errors.New("invalid backup path")
	}
	return clean, nil
}

func safeTree(ctx context.Context, root string) ([]File, error) {
	result := []File{}
	err := walkBackupFiles(ctx, root, func(path, name string) error {
		item, err := checksum(ctx, path, name)
		if err == nil {
			result = append(result, item)
		}
		return err
	})
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, err
}

func walkBackupFiles(ctx context.Context, root string, visit func(path, name string) error) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("file source must be a real directory")
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("file tree contains a symlink")
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("file tree contains a non-regular file")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if _, err = cleanRelative(name); err != nil {
			return err
		}
		return visit(path, name)
	})
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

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

func Create(ctx context.Context, destination, databaseURL, files string) (resultErr error) {
	if destination == "" {
		return errors.New("backup directory is required")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return errors.New("backup directory already exists")
	}
	command, err := commandEnvironment(databaseURL)
	if err != nil {
		return err
	}
	defer command.cleanup()
	serverMajor, idle, err := serverState(ctx, databaseURL)
	if err != nil {
		return err
	}
	if !idle {
		return errors.New("database has active sessions")
	}
	dumpTool := postgresTool("pg_dump", serverMajor)
	dumpMajor, err := toolMajor(ctx, dumpTool)
	if err != nil {
		return err
	}
	if dumpMajor != serverMajor {
		return fmt.Errorf("pg_dump major %d does not match PostgreSQL major %d", dumpMajor, serverMajor)
	}
	parent := filepath.Dir(destination)
	if err = durablefile.MkdirAll(parent, 0700); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(parent, ".pgbase-backup-")
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			resultErr = errors.Join(resultErr, os.RemoveAll(temporary))
		}
	}()
	if err = os.Mkdir(filepath.Join(temporary, "files"), 0700); err != nil {
		return err
	}
	dump := filepath.Join(temporary, "database.dump")
	if err = run(ctx, dumpTool, []string{"--format=custom", "--no-owner", "--no-acl", "--schema=pgbase_meta", "--schema=app", "--schema=pgbase_relation", "--extension=*", "--file", dump}, command.env); err != nil {
		return err
	}
	if err = syncExistingFile(dump); err != nil {
		return err
	}
	databaseFile, err := checksum(ctx, dump, "database.dump")
	if err != nil {
		return err
	}
	entries := []File{}
	if files != "" {
		entries, err = safeTree(ctx, files)
		if err != nil {
			return err
		}
	}
	if err = copyTreeDurably(ctx, files, filepath.Join(temporary, "files"), entries); err != nil {
		return err
	}
	manifest := Manifest{Format: FormatVersion, CreatedAt: time.Now().UTC(), PostgreSQLMajor: serverMajor, Database: databaseFile, Files: entries}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	err = durablefile.WriteExclusive(filepath.Join(temporary, "manifest.json"), 0600, func(file *os.File) error {
		_, writeErr := file.Write(append(encoded, '\n'))
		return writeErr
	}, func(_ string, writeErr error) error { return writeErr })
	if err != nil {
		return err
	}
	if err = syncPath(temporary); err != nil {
		return err
	}
	if _, err = VerifyContext(ctx, temporary); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(temporary, destination); err != nil {
		return err
	}
	complete = true
	// A failure here leaves the published backup in place but not proven
	// durable, like DurableRename's indeterminate publication.
	return syncPath(parent)
}

func copyRegular(ctx context.Context, source, target string) (resultErr error) {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, in.Close()) }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, contextReader{ctx: ctx, reader: in})
	if copyErr == nil {
		copyErr = syncFile(out)
	}
	return errors.Join(copyErr, out.Close())
}

// syncFile and syncPath are replaced by tests to observe or fail durability
// steps. syncPath persists a directory's entries (a no-op on Windows).
var syncFile = func(file *os.File) error { return file.Sync() }
var syncPath = syncDirectory

func syncExistingFile(path string) error {
	file, err := os.OpenFile(path, syncOpenFlag, 0)
	if err != nil {
		return err
	}
	return errors.Join(syncFile(file), file.Close())
}

// copyTreeDurably copies entries from source into the existing directory root
// and syncs every copied file and every directory of the copy, deepest first
// and root last. Renaming root afterwards then publishes durable bytes and
// directory entries, so a database restored or recorded after the rename can
// never commit ahead of the object files it references.
func copyTreeDurably(ctx context.Context, source, root string, entries []File) error {
	directories := map[string]struct{}{root: {}}
	for _, entry := range entries {
		target := filepath.Join(root, filepath.FromSlash(entry.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		for directory := filepath.Dir(target); directory != root && directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
			directories[directory] = struct{}{}
		}
		if err := copyRegular(ctx, filepath.Join(source, filepath.FromSlash(entry.Path)), target); err != nil {
			return err
		}
	}
	ordered := make([]string, 0, len(directories))
	for directory := range directories {
		ordered = append(ordered, directory)
	}
	sort.Slice(ordered, func(i, j int) bool {
		di, dj := strings.Count(ordered[i], string(filepath.Separator)), strings.Count(ordered[j], string(filepath.Separator))
		if di != dj {
			return di > dj
		}
		return ordered[i] < ordered[j]
	})
	for _, directory := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := syncPath(directory); err != nil {
			return err
		}
	}
	return nil
}

// Verify validates a backup using a non-cancelable background context.
// Operations that already have a context should call VerifyContext.
func Verify(directory string) (Manifest, error) {
	return VerifyContext(context.Background(), directory)
}

// VerifyContext validates the manifest, hashes every artifact, and rejects
// extra files while honoring cancellation throughout potentially large trees.
func VerifyContext(ctx context.Context, directory string) (Manifest, error) {
	manifest, _, artifacts, err := readBackupLayout(ctx, directory)
	if err != nil {
		return Manifest{}, err
	}
	for _, entry := range artifacts {
		actual, err := checksum(ctx, filepath.Join(directory, filepath.FromSlash(entry.Path)), entry.Path)
		if err != nil {
			return Manifest{}, err
		}
		if actual != entry {
			return Manifest{}, errors.New("backup artifact hash mismatch")
		}
	}
	return manifest, nil
}

// readBackupLayout validates the inventory without reading file contents.
// The artifact paths it returns are relative to the archive root.
func readBackupLayout(ctx context.Context, directory string) (Manifest, []byte, []File, error) {
	var manifest Manifest
	if err := ctx.Err(); err != nil {
		return manifest, nil, nil, err
	}
	root, err := os.Lstat(directory)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return manifest, nil, nil, errors.New("backup must be a real directory")
	}
	manifestPath := filepath.Join(directory, "manifest.json")
	manifestInfo, err := os.Lstat(manifestPath)
	if err != nil || !manifestInfo.Mode().IsRegular() || manifestInfo.Mode()&os.ModeSymlink != 0 || manifestInfo.Size() > maximumManifestBytes {
		return manifest, nil, nil, errors.New("missing or unsafe backup manifest")
	}
	encoded, err := os.ReadFile(manifestPath)
	if err != nil {
		return manifest, nil, nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&manifest); err != nil || manifest.Format != FormatVersion || manifest.PostgreSQLMajor < 10 || manifest.Database.Path != "database.dump" {
		return Manifest{}, nil, nil, errors.New("invalid backup manifest")
	}
	var extra any
	if err = decoder.Decode(&extra); err != io.EOF {
		return Manifest{}, nil, nil, errors.New("invalid backup manifest")
	}
	expected := make(map[string]struct{}, len(manifest.Files))
	artifacts := append([]File{manifest.Database}, manifest.Files...)
	for index, entry := range artifacts {
		if err := ctx.Err(); err != nil {
			return Manifest{}, nil, nil, err
		}
		_, err := cleanRelative(entry.Path)
		digest, digestErr := hex.DecodeString(entry.SHA256)
		if err != nil || entry.Size < 0 || digestErr != nil || len(digest) != sha256.Size {
			return Manifest{}, nil, nil, errors.New("invalid backup manifest")
		}
		if index > 0 {
			if _, duplicate := expected[entry.Path]; duplicate {
				return Manifest{}, nil, nil, errors.New("duplicate backup path")
			}
			if index > 1 && manifest.Files[index-2].Path > entry.Path {
				return Manifest{}, nil, nil, errors.New("backup file inventory mismatch")
			}
			expected[entry.Path] = struct{}{}
			artifacts[index].Path = "files/" + entry.Path
		}
		path := filepath.Join(directory, filepath.FromSlash(artifacts[index].Path))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return Manifest{}, nil, nil, errors.New("missing or unsafe backup artifact")
		}
		if info.Size() != entry.Size {
			return Manifest{}, nil, nil, errors.New("backup artifact size mismatch")
		}
	}
	err = walkBackupFiles(ctx, filepath.Join(directory, "files"), func(_ string, name string) error {
		if _, present := expected[name]; !present {
			return errors.New("backup file inventory mismatch")
		}
		delete(expected, name)
		return nil
	})
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	if len(expected) != 0 {
		return Manifest{}, nil, nil, errors.New("backup file inventory mismatch")
	}
	return manifest, encoded, artifacts, nil
}

func Restore(ctx context.Context, directory, databaseURL, files string) error {
	return restore(ctx, directory, databaseURL, files, run)
}

func restore(ctx context.Context, directory, databaseURL, files string, execute func(context.Context, string, []string, []string) error) (resultErr error) {
	manifest, err := VerifyContext(ctx, directory)
	if err != nil {
		return err
	}
	command, err := commandEnvironment(databaseURL)
	if err != nil {
		return err
	}
	defer command.cleanup()
	serverMajor, idle, err := serverState(ctx, databaseURL)
	if err != nil {
		return err
	}
	if !idle {
		return errors.New("database has active sessions")
	}
	restoreTool := postgresTool("pg_restore", serverMajor)
	restoreMajor, err := toolMajor(ctx, restoreTool)
	if err != nil {
		return err
	}
	if restoreMajor != serverMajor || manifest.PostgreSQLMajor != serverMajor {
		return errors.New("backup, pg_restore, and PostgreSQL major versions must match")
	}
	empty, err := databaseEmpty(ctx, databaseURL)
	if err != nil {
		return err
	}
	if !empty {
		return errors.New("restore target database is not empty")
	}
	if files == "" && len(manifest.Files) != 0 {
		return errors.New("backup contains local files but local file storage is not configured")
	}
	if files != "" {
		if _, err = os.Lstat(files); !os.IsNotExist(err) {
			return errors.New("restore file directory already exists")
		}
		parent := filepath.Dir(files)
		if err = durablefile.MkdirAll(parent, 0700); err != nil {
			return err
		}
		staging, err := os.MkdirTemp(parent, ".pgbase-files-")
		if err != nil {
			return err
		}
		defer func() {
			if staging != "" {
				resultErr = errors.Join(resultErr, os.RemoveAll(staging))
			}
		}()
		// Every object byte and directory entry is durable before pg_restore
		// can commit rows that reference them.
		if err = copyTreeDurably(ctx, filepath.Join(directory, "files"), staging, manifest.Files); err != nil {
			return err
		}
		if err = os.Rename(staging, files); err != nil {
			return err
		}
		staging = ""
		if err = syncPath(parent); err != nil {
			return errors.Join(err, os.RemoveAll(files))
		}
	}
	archive := filepath.Join(directory, "database.dump")
	err = execute(ctx, restoreTool, []string{"--dbname", "", "--single-transaction", "--no-owner", "--no-acl", "--exit-on-error", archive}, command.env)
	if err == nil || files == "" {
		return err
	}
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	rolledBack, probeErr := restoreRolledBack(probe, databaseURL, restoreTool, archive, command.env)
	if rolledBack {
		return errors.Join(err, os.RemoveAll(files))
	}
	return fmt.Errorf("restore did not confirm database commit or rollback; installed files retained at %q: %w", files, errors.Join(err, probeErr))
}

func restoreRolledBack(ctx context.Context, databaseURL, tool, archive string, env []string) (bool, error) {
	// The child may exit before its server backend finishes. Check for an idle
	// database before taking a fresh snapshot that can see any completed commit.
	_, idle, err := serverState(ctx, databaseURL)
	if err != nil || !idle {
		return false, err
	}
	empty, err := databaseEmpty(ctx, databaseURL)
	if err != nil || !empty {
		return false, err
	}
	// An empty target proves rollback only for an archive that would add a
	// relation on commit. Every migrated PgBase archive has this table.
	listing := exec.CommandContext(ctx, tool, "--list", archive)
	listing.Env = env
	contents, err := listing.Output()
	if err != nil {
		return false, fmt.Errorf("inspect restore archive: %w", err)
	}
	return restoreCommitWitness.Match(contents), nil
}
