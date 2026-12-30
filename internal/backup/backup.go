package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

const FormatVersion = 1
const maximumManifestBytes = 16 << 20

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
	dumpTool, err := checkedDumpTool(ctx, serverMajor)
	if err != nil {
		return err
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
	if err = runDump(ctx, dumpTool, dump, "", command.env); err != nil {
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
	encoded, err := encodeManifest(manifest)
	if err != nil {
		return err
	}
	err = durablefile.WriteExclusive(filepath.Join(temporary, "manifest.json"), 0600, func(file *os.File) error {
		_, writeErr := file.Write(encoded)
		return writeErr
	}, nil)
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
	_, copyErr := io.Copy(out, durablefile.ContextReader(ctx, in))
	if copyErr == nil {
		copyErr = syncFile(out)
	}
	return errors.Join(copyErr, out.Close())
}

// syncFile and syncPath are replaced by tests to observe or fail durability
// steps. syncPath persists a directory's entries (a no-op on Windows).
var syncFile = func(file *os.File) error { return file.Sync() }
var syncPath = durablefile.SyncDirectory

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
	if err := installRestoreFiles(ctx, directory, files, manifest.Files); err != nil {
		return err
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

// Install object files before the database can reference them. A failed
// directory sync here is safe to roll back because pg_restore has not run.
func installRestoreFiles(ctx context.Context, directory, files string, entries []File) (resultErr error) {
	if files == "" && len(entries) != 0 {
		return errors.New("backup contains local files but local file storage is not configured")
	}
	if files == "" {
		return nil
	}

	if _, err := os.Lstat(files); !os.IsNotExist(err) {
		return errors.New("restore file directory already exists")
	}
	parent := filepath.Dir(files)
	if err := durablefile.MkdirAll(parent, 0700); err != nil {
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
	if err = copyTreeDurably(ctx, filepath.Join(directory, "files"), staging, entries); err != nil {
		return err
	}
	if err = os.Rename(staging, files); err != nil {
		return err
	}
	staging = ""
	if err = syncPath(parent); err != nil {
		return errors.Join(err, os.RemoveAll(files))
	}
	return nil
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

// DurableRename publishes a file and records its directory entry durably.
// A failure after the move may leave the destination visible.
func DurableRename(source, destination string) error {
	return durablefile.Rename(source, destination)
}
