package filestore

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

type storageLeaseContextKey struct{}

type storageLease struct {
	controller *StorageController
	store      ObjectStore
	revision   int64
	backend    uint32
	conn       *pgx.Conn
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
	releaseSlots := func() {
		<-c.operations
		releaseSubject()
	}
	conn, finish, err := c.operationSession(ctx, reusable)
	if err != nil {
		releaseSlots()
		return ctx, nil, err
	}
	leased, err := c.lockStorageOperation(ctx, conn)
	if err != nil {
		finish(false)
		releaseSlots()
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
			releaseSlots()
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

// Read-only sessions can return to the pool when cancellation has not closed
// the socket. Sessions used for staging own additional locks and must close.
func (c *StorageController) operationSession(ctx context.Context, reusable bool) (*pgx.Conn, func(bool), error) {
	if reusable {
		session, err := c.pool.BorrowCoordinationSession(ctx)
		if err != nil {
			return nil, nil, err
		}
		return session.Conn(), session.Release, nil
	}
	conn, err := c.pool.OpenCoordinationSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	return conn, func(bool) { _ = database.CloseCoordinationSession(context.Background(), conn) }, nil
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
