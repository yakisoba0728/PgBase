// Package durablefile writes files without exposing a partial destination.
package durablefile

import (
	"errors"
	"os"
)

var openExclusiveFile = func(path string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
}

var syncExclusiveFile = func(file *os.File) error { return file.Sync() }
var closeExclusiveFile = func(file *os.File) error { return file.Close() }

// WriteExclusive creates path once, writes and durably syncs its contents, and
// removes the newly created path when any write, sync, or close step fails.
// A non-nil failure maps a stage name and error to the caller's vocabulary.
func WriteExclusive(path string, mode os.FileMode, write func(*os.File) error, failure func(string, error) error) error {
	file, err := openExclusiveFile(path, mode)
	if err != nil {
		return stageError("create", err, failure)
	}
	completed := false
	defer func() {
		if !completed {
			_ = os.Remove(path)
		}
	}()
	if err := writeSynced(file, write, failure); err != nil {
		return err
	}
	completed = true
	return nil
}

// WithSyncedTemp writes and closes a private file before passing its name to
// use. The name stays available for publication or reconciliation until use
// returns. Any temporary name left by use is then removed, even on panic.
// A non-nil failure maps create, write, sync and close errors. Errors from use
// pass through unchanged, including ambiguous publication failures.
func WithSyncedTemp(directory, pattern string, write func(*os.File) error, use func(string) error, failure func(string, error) error) error {
	file, err := os.CreateTemp(directory, pattern)
	if err != nil {
		return stageError("create", err, failure)
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err := writeSynced(file, write, failure); err != nil {
		return err
	}
	return use(name)
}

func writeSynced(file *os.File, write func(*os.File) error, failure func(string, error) error) (resultErr error) {
	defer func() {
		if err := closeExclusiveFile(file); err != nil {
			closeErr := stageError("close", err, failure)
			if resultErr == nil {
				resultErr = closeErr
			} else {
				resultErr = errors.Join(resultErr, closeErr)
			}
		}
	}()
	if err := write(file); err != nil {
		return stageError("write", err, failure)
	}
	if err := syncExclusiveFile(file); err != nil {
		return stageError("sync", err, failure)
	}
	return nil
}

func stageError(stage string, err error, failure func(string, error) error) error {
	if failure != nil {
		if mapped := failure(stage, err); mapped != nil {
			return mapped
		}
	}
	return err
}
