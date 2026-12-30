package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

var ErrBusy = errors.New("another backup operation is running")
var ErrNotFound = errors.New("backup or job not found")

type Entry struct {
	ID              string    `json:"id"`
	CreatedAt       time.Time `json:"createdAt"`
	Size            int64     `json:"size"`
	PostgreSQLMajor int       `json:"postgresqlMajor"`
	SHA256          string    `json:"sha256,omitempty"`
	StorageFormat   string    `json:"storageFormat,omitempty"`
	// StorageProbe is a per-attempt nonce, also embedded in the probe body.
	// Ordinary backups, including older receipts, have no such field.
	StorageProbe string `json:"storageProbe,omitempty"`
	// ImportedAt is when an uploaded archive was published to this
	// repository. CreatedAt keeps the archive's original backup time, so
	// retention orders an import by ImportedAt instead and an old archive is
	// not the first one pruned right after an administrator uploads it.
	ImportedAt time.Time `json:"importedAt,omitzero"`
}

// retentionTime is the instant count-based retention orders an entry by:
// when it entered this repository.
func (e Entry) retentionTime() time.Time {
	if !e.ImportedAt.IsZero() {
		return e.ImportedAt
	}
	return e.CreatedAt
}

type Job struct {
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	BackupID  string    `json:"backupId"`
	Status    string    `json:"status"`
	Phase     string    `json:"phase"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Managed is process-local scheduling metadata. It is deliberately omitted
	// from receipts so a restore receipt remains an operation receipt, not a
	// source of scheduler configuration.
	Managed bool `json:"-"`
}
type ManagerOptions struct {
	LogError   func(context.Context, error)
	Directory  string
	Create     func(context.Context, string) error
	Restore    func(context.Context, string) error
	Repository Repository
	Retention  int
	Lifecycle  Lifecycle
	// OnFailure observes final failed managed jobs after their receipt is
	// updated. It receives only the safe public receipt, never operation errors.
	OnFailure func(context.Context, Job)
	// OnFinish observes every finished create or restore job, successful or
	// not, after its final receipt is recorded.
	OnFinish func(context.Context, Job)
}

type LifecycleEvent struct {
	Operation string
	BackupID  string
	Job       Job
}
type Lifecycle interface {
	BeginBackupOperation(context.Context, *LifecycleEvent) (func(error), error)
}

// Manager owns a private local archive directory and one serialized operation at
// a time. Job receipts survive database restore and process restart. Callbacks
// receive verified directories, never user-selected paths or database URLs.
type Manager struct {
	options   ManagerOptions
	mu        sync.Mutex
	busy      bool
	drained   chan struct{}
	closed    bool
	jobs      map[string]Job
	cancel    context.CancelFunc
	ctx       context.Context
	retention atomic.Pointer[backupRetention]
}

type backupRetention struct {
	keep int
	pin  func(context.Context, pgx.Tx) (bool, error)
}

func NewManager(options ManagerOptions) (*Manager, error) {
	if options.Directory == "" || options.Create == nil || options.Restore == nil {
		return nil, errors.New("backup directory and operation callbacks are required")
	}
	absolute, err := filepath.Abs(options.Directory)
	if err != nil {
		return nil, err
	}
	options.Directory = absolute
	if err = os.MkdirAll(absolute, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(absolute)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("backup directory must be a real private directory")
	}
	if err = os.Chmod(absolute, 0700); err != nil {
		return nil, err
	}
	if options.Repository == nil {
		options.Repository = NewLocalRepository(absolute)
	}
	if err = ensureRepositoryIdentity(absolute, options.Repository); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{options: options, jobs: map[string]Job{}, ctx: ctx, cancel: cancel, drained: make(chan struct{})}
	close(m.drained)
	paths, err := receiptPaths(absolute, ".job.json")
	if err != nil {
		cancel()
		return nil, err
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			cancel()
			return nil, err
		}
		var job Job
		if json.Unmarshal(raw, &job) != nil || !validID(job.ID) {
			continue
		}
		if job.Status == "running" {
			job.Status = "failed"
			job.Phase = "interrupted"
			job.Error = "The process stopped before completion."
			if job.Operation == "restore" {
				job.Error += " Inspect the active target before retrying restore."
			}
			job.UpdatedAt = time.Now().UTC()
			if err = m.persistJob(job); err != nil {
				cancel()
				return nil, err
			}
		}
		m.jobs[job.ID] = job
	}
	return m, nil
}
func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && u.String() == id
}

// Only the filename suffix is a filter. The configured workspace is a literal
// path, including names such as "Backups [local]" on Windows and Unix.
func receiptPaths(directory, suffix string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), suffix) {
			paths = append(paths, filepath.Join(directory, entry.Name()))
		}
	}
	return paths, nil
}

// Job progress replaces the previous receipt. Archive receipts and workspace
// identities use exclusive publication so another writer cannot replace them.
func writeReceipt(path string, value any, publish func(string, string) error) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.WithSyncedTemp(filepath.Dir(path), ".receipt-", func(file *os.File) error {
		_, err := file.Write(append(raw, '\n'))
		return err
	}, func(name string) error { return publish(name, path) }, nil)
}

func (m *Manager) persistJob(job Job) error {
	return writeReceipt(filepath.Join(m.options.Directory, job.ID+".job.json"), job, DurableRename)
}
func (m *Manager) List(ctx context.Context) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return m.options.Repository.List(ctx)
}
func (m *Manager) Job(ctx context.Context, id string) (Job, error) {
	if err := ctx.Err(); err != nil {
		return Job{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return job, nil
}

// RunningJobs lets a console re-attach after a reload. Operations are
// serialized by reserve, so at most one create or restore is running.
func (m *Manager) RunningJobs(ctx context.Context) ([]Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items := []Job{}
	for _, job := range m.jobs {
		if job.Status == "running" {
			items = append(items, job)
		}
	}
	return items, nil
}
func (m *Manager) reserve() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("backup manager is closed")
	}
	if m.busy {
		return ErrBusy
	}
	m.busy = true
	m.drained = make(chan struct{})
	return nil
}
func (m *Manager) release() {
	m.mu.Lock()
	m.busy = false
	close(m.drained)
	m.mu.Unlock()
}
func (m *Manager) Create(ctx context.Context) (Job, error) {
	return m.startGuarded(ctx, "create", uuid.NewString(), nil)
}

// RunScheduled waits for the archive's publication so the durable scheduler
// can retry an interrupted run. Every attempt shares the same archive ID.
func (m *Manager) RunScheduled(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	job, event, finish, err := m.begin(ctx, "create", id, true)
	if err != nil {
		return err
	}
	return m.execute(ctx, job, event, finish)
}

func (m *Manager) Restore(ctx context.Context, id string) (Job, error) {
	return m.restore(ctx, id, nil)
}

// RestoreWithGuard transfers an admission guard to the background operation.
// On error the caller still owns release; on success the worker releases it
// after activation and the final receipt, including failed or cancelled jobs.
func (m *Manager) RestoreWithGuard(ctx context.Context, id string, release func()) (Job, error) {
	return m.restore(ctx, id, release)
}

func (m *Manager) restore(ctx context.Context, id string, release func()) (Job, error) {
	if !validID(id) {
		return Job{}, ErrNotFound
	}
	if _, err := m.options.Repository.Get(ctx, id); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Job{}, ctxErr
		}
		return Job{}, ErrNotFound
	}
	return m.startGuarded(ctx, "restore", id, release)
}
func (m *Manager) startGuarded(ctx context.Context, operation, id string, release func()) (Job, error) {
	job, event, finish, err := m.begin(ctx, operation, id, false)
	if err != nil {
		return Job{}, err
	}
	go func() {
		if release != nil {
			defer release()
		}
		_ = m.execute(m.ctx, job, event, finish)
	}()
	return job, nil
}

func (m *Manager) begin(ctx context.Context, operation, id string, managed bool) (Job, *LifecycleEvent, func(error), error) {
	if err := ctx.Err(); err != nil {
		return Job{}, nil, nil, err
	}
	event := &LifecycleEvent{Operation: operation, BackupID: id}
	finish := func(error) {}
	if m.options.Lifecycle != nil {
		var err error
		finish, err = m.options.Lifecycle.BeginBackupOperation(ctx, event)
		if err != nil {
			finish(err)
			return Job{}, nil, nil, err
		}
	}
	if err := m.reserve(); err != nil {
		finish(err)
		return Job{}, nil, nil, err
	}
	now := time.Now().UTC()
	job := Job{ID: uuid.NewString(), Operation: operation, BackupID: id, Status: "running", Phase: operation, CreatedAt: now, UpdatedAt: now, Managed: managed}
	if err := m.persistJob(job); err != nil {
		m.release()
		finish(err)
		return Job{}, nil, nil, err
	}
	m.mu.Lock()
	m.jobs[job.ID] = job
	m.mu.Unlock()
	return job, event, finish, nil
}
func (m *Manager) execute(parent context.Context, job Job, event *LifecycleEvent, finish func(error)) error {
	defer m.release()
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	ctx = m.progressContext(ctx, job.ID)
	err := m.executeOperation(ctx, job)
	job.UpdatedAt = time.Now().UTC()
	job.Status = "completed"
	job.Phase = "completed"
	if err != nil {
		job.Status = "failed"
		job.Phase = "failed"
		job.Error = "Backup operation failed; the previous target was retained. Check the server diagnostic log."
	}
	m.mu.Lock()
	if receiptErr := m.persistJob(job); receiptErr != nil {
		job.Status = "failed"
		job.Phase = "failed"
		job.Error = "Unable to persist the final backup receipt."
		err = errors.Join(err, receiptErr)
	}
	m.jobs[job.ID] = job
	m.mu.Unlock()
	if err != nil && m.options.LogError != nil {
		m.options.LogError(ctx, err)
	}
	event.Job = job
	if m.options.OnFinish != nil {
		m.options.OnFinish(ctx, job)
	}
	if job.Managed && job.Status == "failed" && m.options.OnFailure != nil {
		notifyCtx, stopNotification := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		m.options.OnFailure(notifyCtx, job)
		stopNotification()
	}
	finish(err)
	return err
}
func (m *Manager) executeOperation(ctx context.Context, job Job) error {
	temp, err := os.MkdirTemp(m.options.Directory, ".job-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	directory := filepath.Join(temp, "backup")
	if job.Operation == "create" {
		if job.Managed {
			published, err := m.resumeScheduledPublication(ctx, job.BackupID, directory)
			if err != nil {
				return err
			}
			if published {
				return m.prune(ctx, job.BackupID)
			}
		}
		if err = m.options.Create(ctx, directory); err != nil {
			return err
		}
		if err = Progress(ctx, "packing_archive"); err != nil {
			return err
		}
		_, err = m.publish(ctx, directory, job.BackupID, time.Time{})
		return err
	}
	if err := m.unpackForRestore(ctx, job.BackupID, directory); err != nil {
		return err
	}
	return m.options.Restore(ctx, directory)
}

// End the repository read lease before switching the application to a new
// database. A failed validation or failed close must prevent activation.
func (m *Manager) unpackForRestore(ctx context.Context, id, directory string) (resultErr error) {
	file, err := m.options.Repository.Open(ctx, id)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	if err := Progress(ctx, "validating_archive"); err != nil {
		return err
	}
	entry, err := m.options.Repository.Get(ctx, id)
	if err != nil {
		return err
	}
	return Unpack(ctx, newVerifiedReadCloser(file, entry), directory)
}

func archiveEntry(id string, manifest Manifest, size int64, digest []byte) Entry {
	return Entry{ID: id, CreatedAt: manifest.CreatedAt, Size: size, PostgreSQLMajor: manifest.PostgreSQLMajor,
		SHA256: hex.EncodeToString(digest), StorageFormat: s3StorageFormat}
}

// publish stores a verified backup directory. A non-zero importedAt marks an
// uploaded archive and orders it for retention by its upload time.
func (m *Manager) publish(ctx context.Context, directory, id string, importedAt time.Time) (Entry, error) {
	var entry Entry
	var manifest Manifest
	digest := sha256.New()
	err := durablefile.WithSyncedTemp(m.options.Directory, ".archive-", func(file *os.File) error {
		var err error
		manifest, err = packVerifiedArchive(ctx, directory, io.MultiWriter(file, digest), maximumUnpackedBytes)
		return err
	}, func(name string) error {
		info, err := os.Stat(name)
		if err != nil {
			return err
		}
		if info.Size() > MaximumArchiveBytes {
			return errors.New("backup archive exceeds limit")
		}
		entry = archiveEntry(id, manifest, info.Size(), digest.Sum(nil))
		entry.ImportedAt = importedAt
		archive, err := os.Open(name)
		if err != nil {
			return err
		}
		return errors.Join(m.options.Repository.Publish(ctx, entry, archive), archive.Close())
	}, nil)
	if err != nil {
		return Entry{}, err
	}
	if err = m.prune(ctx, id); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func (m *Manager) prune(ctx context.Context, currentID string) error {
	repository := m.options.Repository
	retention := m.options.Retention
	storage, _ := repository.(*StorageController)
	var storageRevision int64
	if storage != nil {
		settings, err := storage.Settings(ctx)
		if err != nil {
			return err
		}
		retention = settings.Retention
		storageRevision = settings.Revision
	}
	var pinRuntimeSettings func(context.Context, pgx.Tx) (bool, error)
	if override := m.retention.Load(); override != nil {
		pinRuntimeSettings = override.pin
		if override.keep > 0 {
			retention = override.keep
		}
	}
	if retention <= 0 {
		return nil
	}
	removeEntry := repository.Delete
	if storage != nil {
		// Overlapping passes could delete each other's protected archive.
		release, err := storage.tryBeginPrune(ctx)
		if err != nil || release == nil {
			return err
		}
		defer release()
		removeEntry = func(ctx context.Context, id string) error {
			return storage.deleteForRetention(ctx, id, storageRevision, pinRuntimeSettings)
		}
	}
	entries, err := repository.List(ctx)
	if err != nil {
		return err
	}
	if len(entries) <= retention {
		return nil
	}
	// Repositories list newest backup first by CreatedAt. Retention instead
	// keeps the entries that most recently entered the repository.
	entries = slices.Clone(entries)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].retentionTime().After(entries[j].retentionTime()) })
	remove := len(entries) - retention
	for index := len(entries) - 1; index >= 0 && remove > 0; index-- {
		entry := entries[index]
		if entry.ID == currentID {
			continue
		}
		if err := removeEntry(ctx, entry.ID); err != nil {
			if errors.Is(err, errRetentionChanged) {
				return nil
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		remove--
	}
	return nil
}

// SetRetention supplies the runtime backup retention and a guard that pins its
// durable snapshot through each deletion. Zero falls back to Backup storage.
func (m *Manager) SetRetention(value int, pin func(context.Context, pgx.Tx) (bool, error)) {
	m.retention.Store(&backupRetention{keep: value, pin: pin})
}
func (m *Manager) Upload(ctx context.Context, source io.Reader) (Entry, error) {
	if err := m.reserve(); err != nil {
		return Entry{}, err
	}
	defer m.release()
	temp, err := os.MkdirTemp(m.options.Directory, ".upload-")
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	directory := filepath.Join(temp, "backup")
	if err = Unpack(ctx, source, directory); err != nil {
		return Entry{}, err
	}
	return m.publish(ctx, directory, uuid.NewString(), time.Now().UTC())
}
func (m *Manager) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validID(id) {
		return nil, ErrNotFound
	}
	entry, err := m.options.Repository.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	source, err := m.options.Repository.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	return newVerifiedReadCloser(source, entry), nil
}
func (m *Manager) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validID(id) {
		return ErrNotFound
	}
	if err := m.reserve(); err != nil {
		return err
	}
	defer m.release()
	finish := func(error) {}
	if m.options.Lifecycle != nil {
		event := &LifecycleEvent{Operation: "delete", BackupID: id}
		var err error
		finish, err = m.options.Lifecycle.BeginBackupOperation(ctx, event)
		if err != nil {
			finish(err)
			return err
		}
	}
	err := m.options.Repository.Delete(ctx, id)
	finish(err)
	return err
}
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	done := m.drained
	m.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
