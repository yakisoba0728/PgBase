package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

type LocalRepository struct{ directory string }

func NewLocalRepository(directory string) *LocalRepository {
	return &LocalRepository{directory: directory}
}
func (r *LocalRepository) RepositoryIdentity() string { return "local" }
func (r *LocalRepository) archive(id string) string   { return filepath.Join(r.directory, id+".tar.gz") }
func (r *LocalRepository) metadata(id string) string  { return filepath.Join(r.directory, id+".json") }

func (r *LocalRepository) Publish(ctx context.Context, entry Entry, source io.Reader) error {
	_, err := r.publish(ctx, entry, source)
	return err
}

// attempted reports whether the immutable archive name could have been
// published by this call, even when the filesystem returned an error.
func (r *LocalRepository) publish(ctx context.Context, entry Entry, source io.Reader) (attempted bool, err error) {
	if !validID(entry.ID) {
		return false, ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := os.Lstat(r.metadata(entry.ID)); err == nil {
		return false, os.ErrExist
	} else if !os.IsNotExist(err) {
		return false, err
	}
	temporary, err := os.CreateTemp(r.directory, ".archive-")
	if err != nil {
		return false, err
	}
	name := temporary.Name()
	defer func() { _ = os.Remove(name) }()
	_, copyErr := io.Copy(temporary, contextReader{ctx: ctx, reader: source})
	err = errors.Join(copyErr, temporary.Sync(), temporary.Close(), ctx.Err())
	if err != nil {
		return false, err
	}
	// Publish the archive before its receipt without requiring Windows volumes
	// to support hard links or replacing another writer's archive.
	err = durablefile.PublishExclusive(name, r.archive(entry.ID))
	return !archiveLinkRejected(err), r.finishArchive(ctx, entry, name, err)
}

// Only a direct rejection of the link itself rules out publication. A sync
// error, an ambiguous I/O failure or a conflicting writer must keep the fence.
// The controller still checks both names under the original session lease.
func archiveLinkRejected(err error) bool {
	link, ok := err.(*os.LinkError)
	if !ok || link.Op != "link" {
		return false
	}
	return errors.Is(link.Err, os.ErrPermission) || errors.Is(link.Err, errors.ErrUnsupported) ||
		link.Err == syscall.ENOSPC || link.Err == syscall.EDQUOT || link.Err == syscall.EROFS ||
		link.Err == syscall.EMLINK || link.Err == syscall.EXDEV
}

func (r *LocalRepository) finishArchive(ctx context.Context, entry Entry, temporary string, publishErr error) error {
	if publishErr != nil {
		// On Unix the link may have succeeded before its directory sync
		// failed. Never attach this receipt to another writer's archive.
		source, sourceErr := os.Lstat(temporary)
		archive, archiveErr := os.Lstat(r.archive(entry.ID))
		if sourceErr != nil || archiveErr != nil || !os.SameFile(source, archive) {
			return publishErr
		}
	}
	// Once the archive is visible, finish its receipt even if the caller
	// cancels. If the write fails, a scheduled retry can reconcile the archive.
	receiptErr := r.publishArchiveEntry(context.WithoutCancel(ctx), entry)
	return errors.Join(publishErr, receiptErr)
}

func (r *LocalRepository) publicationAbsent(id string) bool {
	if !validID(id) {
		return false
	}
	if workspace, err := os.Stat(r.directory); err != nil || !workspace.IsDir() {
		return false
	}
	for _, path := range []string{r.archive(id), r.metadata(id)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

func (r *LocalRepository) openUnpublishedArchive(ctx context.Context, id string) (io.ReadCloser, error) {
	return r.Open(ctx, id)
}

func (r *LocalRepository) publishArchiveEntry(ctx context.Context, entry Entry) error {
	if !validID(entry.ID) {
		return ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeReceipt(r.metadata(entry.ID), entry, durablefile.PublishExclusive)
}
func (r *LocalRepository) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(r.archive(id))
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	return file, err
}
func (r *LocalRepository) Get(ctx context.Context, id string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	if !validID(id) {
		return Entry{}, ErrNotFound
	}
	raw, err := os.ReadFile(r.metadata(id))
	if os.IsNotExist(err) {
		return Entry{}, ErrNotFound
	}
	if err != nil {
		return Entry{}, err
	}
	var entry Entry
	if json.Unmarshal(raw, &entry) != nil || entry.ID != id {
		return Entry{}, ErrNotFound
	}
	info, err := os.Stat(r.archive(id))
	if os.IsNotExist(err) {
		return Entry{}, ErrNotFound
	}
	if err != nil {
		return Entry{}, err
	}
	if !info.Mode().IsRegular() {
		// A directory cannot count as a retained backup.
		return Entry{}, ErrInvalidStorage
	}
	return entry, nil
}
func (r *LocalRepository) List(ctx context.Context) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths, err := receiptPaths(r.directory, ".json")
	if err != nil {
		return nil, err
	}
	return r.readReceipts(ctx, paths)
}

func (r *LocalRepository) readReceipts(ctx context.Context, paths []string) ([]Entry, error) {
	entries := []Entry{}
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		entry, err := r.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			// Also skips jobs, workspace metadata and backups pruned during the scan.
			continue
		}
		if err != nil {
			return nil, err
		}
		if !entry.isStorageProbe() {
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].CreatedAt.After(entries[j].CreatedAt) })
	return entries, nil
}
func (r *LocalRepository) removeArchive(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(r.archive(id))
	if os.IsNotExist(err) {
		return ErrNotFound
	}
	return err
}
func (r *LocalRepository) Delete(ctx context.Context, id string) error {
	if err := r.removeArchive(ctx, id); err != nil {
		return err
	}
	// An interrupted publication can have an archive without a receipt.
	// Removing that archive completes the deletion on this first attempt.
	if err := os.Remove(r.metadata(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
func (r *LocalRepository) Discard(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Keep the receipt when an archive is busy, and let the caller retry
	// cleanup before clearing its pending storage operation.
	for _, path := range []string{r.archive(id), r.metadata(id)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
