package filestore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/validation"
)

var ErrStorageConflict = errors.New("storage settings conflict")

// ErrStorageMissingObjectDenied reports a bucket that answers a read of a
// missing key with AccessDenied instead of NoSuchKey. AWS does this when the
// credentials lack s3:ListBucket. Storage migration and download not-found
// handling cannot tell a missing object from a denied one on such a bucket.
var ErrStorageMissingObjectDenied = errors.New("storage bucket denies reads of missing objects; grant s3:ListBucket so they return 404")

const storageTransitionLock int64 = 0x7067626173650034
const storageCleanupLock int64 = 0x706762617365003a
const maximumStorageOperations = 64

func lockStorageTransition(ctx context.Context, tx pgx.Tx) error {
	// Wait behind retired-source cleanup before joining the exclusive transition
	// queue, where PostgreSQL would also make new shared file leases wait.
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, storageCleanupLock); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, storageTransitionLock)
	return err
}

type StorageConfig struct {
	Driver, LocalDirectory, Bucket, Region, Endpoint, AccessKey, SecretKey string
	UsePathStyle, AllowInsecureLoopback                                    bool
}
type StorageSettings struct {
	Driver           string `json:"driver"`
	Bucket           string `json:"bucket"`
	Region           string `json:"region"`
	Endpoint         string `json:"endpoint"`
	AccessKey        string `json:"accessKey"`
	UsePathStyle     bool   `json:"usePathStyle"`
	SecretConfigured bool   `json:"secretConfigured"`
	Revision         int64  `json:"revision"`
}
type StorageUpdate struct {
	Driver, Bucket, Region, Endpoint, AccessKey, SecretKey string
	UsePathStyle, ClearSecret                              bool
	Revision                                               int64
}

type storageLeaseContextKey struct{}

type storageLease struct {
	controller *StorageController
	store      ObjectStore
	revision   int64
	backend    uint32
	conn       *pgx.Conn
}

type StorageController struct {
	pool                  *database.Pool
	key                   [32]byte
	localDirectory        string
	allowInsecureLoopback bool
	mu                    sync.RWMutex
	revision              int64
	store                 ObjectStore
	operations            chan struct{}
	subjects              storageSubjectSlots
	recorder              observability.Recorder
}

// BeginStorageOperation prevents a destination transition until a compound
// operation has either attached or queued every object it created. A request
// first takes one of its subject's slots (see WithStorageAdmissionSubject) and
// then one of the shared slots, so a subject over its share waits without
// holding a shared slot.
func (c *StorageController) BeginStorageOperation(ctx context.Context) (context.Context, func(), error) {
	return c.beginOperation(ctx, false)
}

// beginReadOperation leases the destination for one object read. The read's
// coordination session never leaves the controller (the store only sees the
// context value, not the connection), so the session can be reused by the
// next read instead of being opened and closed for every download.
func (c *StorageController) beginReadOperation(ctx context.Context) (context.Context, func(), error) {
	return c.beginOperation(ctx, true)
}

// beginOperation admits the caller's subject slot, then a shared slot, then a
// coordination session. Every failure and the returned release give back the
// shared slot and then the subject slot, whether the session is reused or
// closed.
func (c *StorageController) beginOperation(ctx context.Context, reusable bool) (context.Context, func(), error) {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		return ctx, func() {}, ctx.Err()
	}
	releaseSubject, err := c.subjects.admit(ctx)
	if err != nil {
		return ctx, nil, err
	}
	select {
	case c.operations <- struct{}{}:
	case <-ctx.Done():
		releaseSubject()
		return ctx, nil, ctx.Err()
	}
	var conn *pgx.Conn
	var finish func(reuse bool)
	if reusable {
		session, err := c.pool.BorrowCoordinationSession(ctx)
		if err != nil {
			<-c.operations
			releaseSubject()
			return ctx, nil, err
		}
		conn, finish = session.Conn(), session.Release
	} else {
		var err error
		conn, err = c.pool.OpenCoordinationSession(ctx)
		if err != nil {
			<-c.operations
			releaseSubject()
			return ctx, nil, err
		}
		finish = func(bool) { _ = database.CloseCoordinationSession(context.Background(), conn) }
	}
	leased, err := c.lockStorageOperation(ctx, conn)
	if err != nil {
		finish(false)
		<-c.operations
		releaseSubject()
		return ctx, nil, err
	}
	// Cancellation invalidates the destination lease promptly, but bounded CPU
	// work (for example an image decoder) may still be finishing. Keep its
	// admission slot until the operation's owner actually returns or closes the
	// reader, otherwise canceled work can escape the concurrency bound.
	//
	// The owner keeps using conn after this function returns (staged-object
	// locks in staging.go), and *pgx.Conn is not safe for concurrent use: a
	// Close racing an owner query panics inside pgconn on the cancellation
	// goroutine, outside any HTTP recover. Cancellation therefore only closes
	// the socket, which net.Conn allows from any goroutine. PostgreSQL ends the
	// session and drops its locks on EOF, and the owner's next use of conn fails
	// fast. Every *pgx.Conn call stays on the owner's goroutine.
	socket := conn.PgConn().Conn()
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	var releaseOnce sync.Once
	return leased, func() {
		releaseOnce.Do(func() {
			// A session whose socket cancellation may have closed is never
			// reused; stop reports true only if that callback never started.
			finish(stop())
			<-c.operations
			releaseSubject()
		})
	}, nil
}

// The caller owns conn and releases the session lock by closing it.
func (c *StorageController) lockStorageOperation(ctx context.Context, conn *pgx.Conn) (context.Context, error) {
	if _, err := conn.Exec(ctx, `select pg_advisory_lock_shared($1)`, storageTransitionLock); err != nil {
		return ctx, err
	}
	settings, encrypted, err := loadStorageSettings(ctx, conn)
	if err != nil {
		return ctx, err
	}
	store, err := c.storeForSettings(ctx, settings, encrypted)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, storageLeaseContextKey{}, storageLease{controller: c, store: store, revision: settings.Revision, backend: conn.PgConn().PID(), conn: conn}), nil
}

func NewStorageController(ctx context.Context, pool *database.Pool, tokenSecret []byte, startup StorageConfig) (*StorageController, error) {
	if pool == nil || len(tokenSecret) < 32 {
		return nil, ErrInvalid
	}
	c := &StorageController{pool: pool, localDirectory: startup.LocalDirectory, allowInsecureLoopback: startup.AllowInsecureLoopback, operations: make(chan struct{}, maximumStorageOperations)}
	c.key = sha256.Sum256(append(append([]byte(nil), tokenSecret...), []byte("\x00file-s3-secret-v1")...))
	if err := c.seed(ctx, startup); err != nil {
		return nil, err
	}
	if err := c.refresh(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *StorageController) seed(ctx context.Context, startup StorageConfig) error {
	driver := startup.Driver
	if driver == "" {
		driver = "local"
	}
	var encrypted []byte
	var err error
	if startup.SecretKey != "" {
		encrypted, err = c.encrypt([]byte(startup.SecretKey))
		if err != nil {
			return err
		}
	}
	_, err = c.pool.Exec(ctx, `insert into pgbase_meta.file_storage_settings(singleton,driver,s3_bucket,s3_region,s3_endpoint,s3_access_key,s3_secret_ciphertext,s3_use_path_style) values(true,$1,$2,$3,$4,$5,$6,$7) on conflict(singleton) do nothing`, driver, startup.Bucket, startup.Region, startup.Endpoint, startup.AccessKey, encrypted, startup.UsePathStyle)
	return err
}

func (c *StorageController) Settings(ctx context.Context) (StorageSettings, error) {
	s, _, err := c.load(ctx)
	return s, err
}
func (c *StorageController) load(ctx context.Context) (StorageSettings, []byte, error) {
	return loadStorageSettings(ctx, c.pool)
}

type storageSettingsQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func loadStorageSettings(ctx context.Context, query storageSettingsQuerier) (StorageSettings, []byte, error) {
	var s StorageSettings
	var encrypted []byte
	err := query.QueryRow(ctx, `select driver,s3_bucket,s3_region,s3_endpoint,s3_access_key,s3_secret_ciphertext,s3_use_path_style,revision from pgbase_meta.file_storage_settings where singleton`).Scan(&s.Driver, &s.Bucket, &s.Region, &s.Endpoint, &s.AccessKey, &encrypted, &s.UsePathStyle, &s.Revision)
	s.SecretConfigured = len(encrypted) > 0
	return s, encrypted, err
}
func (c *StorageController) refresh(ctx context.Context) error {
	s, encrypted, err := c.load(ctx)
	if err != nil {
		return err
	}
	store, err := c.storeForSettings(ctx, s, encrypted)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.store = store
	c.revision = s.Revision
	c.mu.Unlock()
	return nil
}
func (c *StorageController) storeForSettings(ctx context.Context, s StorageSettings, encrypted []byte) (ObjectStore, error) {
	c.mu.RLock()
	if c.store != nil && c.revision == s.Revision {
		store := c.store
		c.mu.RUnlock()
		return store, nil
	}
	c.mu.RUnlock()
	return c.build(ctx, s, encrypted)
}
func (c *StorageController) build(ctx context.Context, s StorageSettings, encrypted []byte) (ObjectStore, error) {
	if err := c.validate(s); err != nil {
		return nil, err
	}
	if s.Driver == "local" {
		if c.localDirectory == "" {
			return nil, errors.New("local file storage is not configured")
		}
		return NewLocalStore(c.localDirectory)
	}
	secret, err := c.decrypt(encrypted)
	if err != nil {
		return nil, err
	}
	return NewS3Store(ctx, S3Config{Bucket: s.Bucket, Region: s.Region, Endpoint: s.Endpoint, AccessKey: s.AccessKey, SecretKey: string(secret), UsePathStyle: s.UsePathStyle})
}

// SetRecorder reports each object store call as a bounded storage operation.
// Call it before the controller serves requests.
func (c *StorageController) SetRecorder(recorder observability.Recorder) {
	c.recorder = recorder
}

// observe records one object store call. A missing object is a normal answer
// for reads and deletes, not a storage failure.
func (c *StorageController) observe(ctx context.Context, operation observability.Operation, started time.Time, err error) {
	if c.recorder == nil {
		return
	}
	outcome := observability.OutcomeSuccess
	switch {
	case err == nil, errors.Is(err, ErrNotFound), errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, context.Canceled):
		outcome = observability.OutcomeCanceled
	default:
		outcome = observability.OutcomeFailure
	}
	c.recorder.Record(ctx, observability.OperationEvent(operation, outcome, time.Since(started)))
}

func (c *StorageController) Put(ctx context.Context, key string, body io.Reader) error {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		started := time.Now()
		err := lease.store.Put(ctx, key, body)
		c.observe(ctx, observability.OperationStoragePut, started, err)
		return err
	}
	leased, release, err := c.BeginStorageOperation(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.Put(leased, key, body)
}

// PutSized forwards the declared size to the leased store so S3 uploads of
// non-seekable bodies carry Content-Length instead of a chunked body.
func (c *StorageController) PutSized(ctx context.Context, key string, body io.Reader, size int64) error {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		return putObject(ctx, lease.store, key, body, size)
	}
	leased, release, err := c.BeginStorageOperation(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.PutSized(leased, key, body, size)
}
func (c *StorageController) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		started := time.Now()
		reader, err := lease.store.Open(ctx, key)
		c.observe(ctx, observability.OperationStorageGet, started, err)
		return reader, err
	}
	leased, release, err := c.beginReadOperation(ctx)
	if err != nil {
		return nil, err
	}
	reader, err := c.Open(leased, key)
	if err != nil {
		release()
		return nil, err
	}
	return &leasedReader{ReadCloser: reader, release: release}, nil
}

// OpenRange preserves both the backend's range capability and the storage
// lease until the response body is closed, just like a complete object read.
func (c *StorageController) OpenRange(ctx context.Context, key string, requested ByteRange) (RangeRead, error) {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		store, ok := lease.store.(ObjectRangeStore)
		if !ok {
			return RangeRead{}, ErrInvalid
		}
		started := time.Now()
		result, err := store.OpenRange(ctx, key, requested)
		c.observe(ctx, observability.OperationStorageGet, started, err)
		return result, err
	}
	leased, release, err := c.beginReadOperation(ctx)
	if err != nil {
		return RangeRead{}, err
	}
	result, err := c.OpenRange(leased, key, requested)
	if err != nil {
		release()
		return result, err
	}
	result.Body = &leasedReader{ReadCloser: result.Body, release: release}
	return result, nil
}

func (c *StorageController) Delete(ctx context.Context, key string) error {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		started := time.Now()
		err := lease.store.Delete(ctx, key)
		c.observe(ctx, observability.OperationStorageDelete, started, err)
		return err
	}
	leased, release, err := c.BeginStorageOperation(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.Delete(leased, key)
}

// GuardStoragePublication serializes a metadata publication with destination
// transitions and rejects bytes written through a lease whose session was
// lost before the publication transaction began.
func (c *StorageController) GuardStoragePublication(ctx context.Context, tx pgx.Tx) error {
	lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease)
	if !ok || lease.controller != c {
		return ErrStorageConflict
	}
	// The coordination session already owns a shared transition lock. A
	// blocking second shared lock can queue behind an exclusive waiter while
	// that waiter is itself waiting for this operation's first lock. Fail the
	// publication so its caller can retry after releasing the lease instead of
	// waiting in that self-deadlock.
	var acquired bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared($1)`, storageTransitionLock).Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return ErrStorageConflict
	}
	var owned bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and pid=$1 and database=(select oid from pg_database where datname=current_database()) and classid=($2::bigint >> 32)::oid and objid=($2::bigint & 4294967295)::oid and objsubid=1 and mode='ShareLock' and granted)`, int32(lease.backend), storageTransitionLock).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return ErrStorageConflict
	}
	var revision int64
	if err := tx.QueryRow(ctx, `select revision from pgbase_meta.file_storage_settings where singleton`).Scan(&revision); err != nil {
		return err
	}
	if revision != lease.revision {
		return ErrStorageConflict
	}
	return nil
}

type leasedReader struct {
	io.ReadCloser
	release func()
}

func (r *leasedReader) Close() error {
	err := r.ReadCloser.Close()
	r.release()
	return err
}

func (c *StorageController) Update(ctx context.Context, in StorageUpdate) (StorageSettings, error) {
	if in.Revision < 1 {
		return StorageSettings{}, invalidStorageField("revision")
	}
	var result StorageSettings
	err := c.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockStorageTransition(ctx, tx); err != nil {
			return err
		}
		var old StorageSettings
		var oldSecret []byte
		if err := tx.QueryRow(ctx, `select driver,s3_bucket,s3_region,s3_endpoint,s3_access_key,s3_secret_ciphertext,s3_use_path_style,revision from pgbase_meta.file_storage_settings where singleton for update`).Scan(&old.Driver, &old.Bucket, &old.Region, &old.Endpoint, &old.AccessKey, &oldSecret, &old.UsePathStyle, &old.Revision); err != nil {
			return err
		}
		if old.Revision != in.Revision {
			return ErrStorageConflict
		}
		secret := oldSecret
		if in.ClearSecret {
			secret = nil
		} else if in.SecretKey != "" {
			var err error
			secret, err = c.encrypt([]byte(in.SecretKey))
			if err != nil {
				return err
			}
		}
		candidate := StorageSettings{Driver: in.Driver, Bucket: in.Bucket, Region: in.Region, Endpoint: in.Endpoint, AccessKey: in.AccessKey, UsePathStyle: in.UsePathStyle, SecretConfigured: len(secret) > 0, Revision: old.Revision + 1}
		if err := c.validate(candidate); err != nil {
			return err
		}
		if location(old) != location(candidate) {
			var count int
			if err := tx.QueryRow(ctx, `select (select count(*) from pgbase_meta.record_files)+(select count(*) from pgbase_meta.record_file_variants)+(select count(*) from pgbase_meta.extension_objects)+(select count(*) from pgbase_meta.file_object_deletions)`).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return ErrStorageConflict
			}
		}
		candidateStore, err := c.build(ctx, candidate, secret)
		if err != nil {
			return ErrInvalid
		}
		if candidate.Driver == "s3" {
			if err := probeStore(ctx, candidateStore); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `update pgbase_meta.file_storage_settings set driver=$1,s3_bucket=$2,s3_region=$3,s3_endpoint=$4,s3_access_key=$5,s3_secret_ciphertext=$6,s3_use_path_style=$7,revision=revision+1,updated_at=CURRENT_TIMESTAMP where singleton`, candidate.Driver, candidate.Bucket, candidate.Region, candidate.Endpoint, candidate.AccessKey, secret, candidate.UsePathStyle)
		result = candidate
		return err
	})
	if err != nil {
		return StorageSettings{}, err
	}
	c.mu.Lock()
	c.revision = 0
	c.mu.Unlock()
	err = c.refresh(ctx)
	return result, err
}
func location(s StorageSettings) string {
	if s.Driver == "local" {
		return "local"
	}
	return strings.Join([]string{s.Driver, s.Bucket, storageEndpointIdentity(s.Endpoint)}, "\x00")
}

func storageEndpointIdentity(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return endpoint
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	} else if !strings.Contains(host, ":") {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	port := u.Port()
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		port = ""
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}
func (c *StorageController) validate(s StorageSettings) error {
	if s.Driver == "local" {
		if c.localDirectory == "" {
			return invalidStorageField("driver")
		}
		return nil
	}
	if s.Driver != "s3" {
		return invalidStorageField("driver")
	}
	for _, value := range []struct{ field, value string }{{"bucket", s.Bucket}, {"region", s.Region}} {
		if value.value == "" {
			return invalidStorageField(value.field)
		}
	}
	if (s.AccessKey == "") != !s.SecretConfigured {
		return invalidStorageField("secretKey")
	}
	if s.Endpoint != "" {
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.Hostname() == "" {
			return invalidStorageField("endpoint")
		}
		if u.Scheme != "https" {
			ip := net.ParseIP(u.Hostname())
			if u.Scheme != "http" || !c.allowInsecureLoopback || ip == nil || !ip.IsLoopback() {
				return invalidStorageField("endpoint")
			}
		}
	}
	for _, value := range []struct {
		field, value string
		maximum      int
	}{{"bucket", s.Bucket, 255}, {"region", s.Region, 128}, {"endpoint", s.Endpoint, 2048}, {"accessKey", s.AccessKey, 512}} {
		if len(value.value) > value.maximum {
			return invalidStorageField(value.field)
		}
	}
	return nil
}
func invalidStorageField(field string) error {
	return errors.Join(ErrInvalid, &validation.Error{Details: []validation.Detail{{Field: field, Code: "invalid"}}})
}
func (c *StorageController) Test(ctx context.Context) error {
	s, encrypted, err := c.load(ctx)
	if err != nil {
		return err
	}
	if s.Driver != "s3" {
		return ErrInvalid
	}
	store, err := c.build(ctx, s, encrypted)
	if err != nil {
		return ErrInvalid
	}
	return probeStore(ctx, store)
}

func probeStore(ctx context.Context, store ObjectStore) error {
	key := "objects/" + uuid.NewString()
	marker := make([]byte, 32)
	if _, err := rand.Read(marker); err != nil {
		return err
	}
	put := false
	defer func() {
		if put {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = store.Delete(cleanup, key)
		}
	}()
	// Upload through a non-seekable reader with the declared size, the same
	// transport path file uploads take, so the test cannot pass on a bucket
	// that only accepts bodies the SDK could measure by seeking.
	if err := putObject(ctx, store, key, io.MultiReader(bytes.NewReader(marker)), int64(len(marker))); err != nil {
		return err
	}
	put = true
	r, err := store.Open(ctx, key)
	if err != nil {
		return err
	}
	got, readErr := io.ReadAll(io.LimitReader(r, 33))
	closeErr := r.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	if subtle.ConstantTimeCompare(got, marker) != 1 {
		return errors.New("S3 test content mismatch")
	}
	if err = store.Delete(ctx, key); err != nil {
		return err
	}
	put = false
	return probeMissingObject(ctx, store)
}

// probeMissingObject reads a key that was never written. PgBase relies on a
// missing object being reported as ErrNotFound: storage migration checks the
// destination before every first copy, and downloads map it to 404.
func probeMissingObject(ctx context.Context, store ObjectStore) error {
	r, err := store.Open(ctx, "objects/"+uuid.NewString())
	if err == nil {
		_ = r.Close()
		return errors.New("storage test read an object that was never written")
	}
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if s3AccessDenied(err) {
		return fmt.Errorf("%w: %v", ErrStorageMissingObjectDenied, err)
	}
	return err
}

func (c *StorageController) encrypt(value []byte) ([]byte, error) {
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, value, []byte("file-s3-secret-v1")), nil
}
func (c *StorageController) decrypt(value []byte) ([]byte, error) {
	if len(value) == 0 {
		return nil, nil
	}
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(value) < aead.NonceSize() {
		return nil, ErrInvalid
	}
	return aead.Open(nil, value[:aead.NonceSize()], value[aead.NonceSize():], []byte("file-s3-secret-v1"))
}
