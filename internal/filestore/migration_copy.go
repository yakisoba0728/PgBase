package filestore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

const maximumMigrationObjectBytes int64 = 8 << 30

// Stage the source once. Only a confirmed missing destination can acquire a
// create intent. An identical existing object belongs to the destination and
// must survive any later cancellation.
func copyVerifiedWithIntent(ctx context.Context, source, destination ObjectStore, key, scratchDirectory string, beforeCreate func() error) (int64, []byte, bool, error) {
	in, err := source.Open(ctx, key)
	if err != nil {
		return 0, nil, false, err
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(scratchDirectory, "pgbase-storage-migration-*")
	if err != nil {
		return 0, nil, false, fmt.Errorf("create storage migration scratch file: %w", err)
	}
	// Unlink on filesystems that allow it so an interrupted worker leaves nothing behind.
	if name := tmp.Name(); os.Remove(name) != nil {
		defer func() { _ = os.Remove(name) }()
	}
	defer func() { _ = tmp.Close() }()
	size, digest, err := hashMigrationObject(ctx, in, tmp)
	if err != nil {
		return 0, nil, false, err
	}
	if size > maximumMigrationObjectBytes {
		return 0, nil, false, ErrInvalid
	}
	existing, existingErr := destination.Open(ctx, key)
	if existingErr == nil {
		same, err := matchMigrationObject(ctx, existing, size, digest)
		if err != nil {
			return 0, nil, false, err
		}
		if !same {
			return 0, nil, false, ErrStorageConflict
		}
		return size, digest, false, nil
	}
	if !errors.Is(existingErr, ErrNotFound) {
		// Never write over an unknown destination state: the existence check
		// is what protects a different object already stored at this key.
		if s3AccessDenied(existingErr) {
			return 0, nil, false, fmt.Errorf("%w: %v", ErrStorageMissingObjectDenied, existingErr)
		}
		return 0, nil, false, existingErr
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, false, err
	}
	if beforeCreate != nil {
		if err := beforeCreate(); err != nil {
			return 0, nil, false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, false, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, nil, false, err
	}
	err = destination.Put(ctx, key, tmp)
	if err != nil {
		return 0, nil, false, err
	}
	out, err := destination.Open(ctx, key)
	if err != nil {
		return 0, nil, false, err
	}
	same, err := matchMigrationObject(ctx, out, size, digest)
	if err != nil || !same {
		discardMigrationCopy(ctx, destination, key)
		if err == nil {
			err = errors.New("copied object digest mismatch")
		}
		return 0, nil, false, err
	}
	return size, digest, true, nil
}

// One sentinel byte distinguishes an oversized object from an exact fit.
func hashMigrationObject(ctx context.Context, body io.Reader, copyTo io.Writer) (int64, []byte, error) {
	hash := sha256.New()
	var sink io.Writer = hash
	if copyTo != nil {
		sink = io.MultiWriter(copyTo, hash)
	}
	n, err := io.Copy(sink, io.LimitReader(durablefile.ContextReader(ctx, body), maximumMigrationObjectBytes+1))
	if err == nil {
		err = ctx.Err()
	}
	return n, hash.Sum(nil), err
}

func matchMigrationObject(ctx context.Context, body io.ReadCloser, size int64, digest []byte) (same bool, resultErr error) {
	defer func() {
		if err := body.Close(); resultErr == nil && err != nil {
			same, resultErr = false, err
		}
	}()
	n, actual, err := hashMigrationObject(ctx, body, nil)
	if err != nil {
		return false, err
	}
	return size == n && hmac.Equal(digest, actual), nil
}

func discardMigrationCopy(ctx context.Context, destination ObjectStore, key string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = destination.Delete(cleanup, key)
}
