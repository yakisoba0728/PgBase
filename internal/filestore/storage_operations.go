package filestore

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
	"github.com/yakisoba0728/PgBase/internal/observability"
)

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

// A nil release means the caller already owns this controller's lease.
// A different controller's lease cannot select the store for an operation.
func (c *StorageController) leasedStore(ctx context.Context, read bool) (context.Context, ObjectStore, func(), error) {
	if lease, ok := ctx.Value(storageLeaseContextKey{}).(storageLease); ok && lease.controller == c {
		return ctx, lease.store, nil, nil
	}
	begin := c.BeginStorageOperation
	if read {
		begin = c.beginReadOperation
	}
	leased, release, err := begin(ctx)
	if err != nil {
		return ctx, nil, nil, err
	}
	lease := leased.Value(storageLeaseContextKey{}).(storageLease)
	return leased, lease.store, release, nil
}

func (c *StorageController) writeStore(ctx context.Context, operation observability.Operation, write func(context.Context, ObjectStore) error) error {
	ctx, store, release, err := c.leasedStore(ctx, false)
	if err != nil {
		return err
	}
	if release != nil {
		defer release()
	}
	started := time.Now()
	err = write(ctx, store)
	c.observe(ctx, operation, started, err)
	return err
}

func (c *StorageController) Put(ctx context.Context, key string, body io.Reader) error {
	return c.PutSized(ctx, key, body, -1)
}

// PutSized forwards a known length to S3, including for non-seekable bodies.
// A negative size uses the store's ordinary streaming Put.
func (c *StorageController) PutSized(ctx context.Context, key string, body io.Reader, size int64) error {
	return c.writeStore(ctx, observability.OperationStoragePut, func(ctx context.Context, store ObjectStore) error {
		return putObject(ctx, store, key, body, size)
	})
}

func (c *StorageController) Delete(ctx context.Context, key string) error {
	return c.writeStore(ctx, observability.OperationStorageDelete, func(ctx context.Context, store ObjectStore) error {
		return store.Delete(ctx, key)
	})
}

func (c *StorageController) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	result, err := c.openLeased(ctx, key, nil)
	return result.Body, err
}

func (c *StorageController) OpenRange(ctx context.Context, key string, requested ByteRange) (RangeRead, error) {
	return c.openLeased(ctx, key, &requested)
}

// A standalone read owns its lease until Close. Compound reads leave that
// ownership with their caller, including when an open fails.
func (c *StorageController) openLeased(ctx context.Context, key string, requested *ByteRange) (RangeRead, error) {
	ctx, store, release, err := c.leasedStore(ctx, true)
	if err != nil {
		return RangeRead{}, err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	var result RangeRead
	started := time.Now()
	if requested == nil {
		result.Body, err = store.Open(ctx, key)
	} else {
		ranges, ok := store.(ObjectRangeStore)
		if !ok {
			return RangeRead{}, ErrInvalid
		}
		result, err = ranges.OpenRange(ctx, key, *requested)
	}
	c.observe(ctx, observability.OperationStorageGet, started, err)
	if err != nil {
		if requested == nil {
			return RangeRead{}, err
		}
		return result, err
	}
	if release != nil {
		result.Body = durablefile.ReleaseOnClose(result.Body, release)
		release = nil
	}
	return result, nil
}
