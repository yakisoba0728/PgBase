package filestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

type LocalStore struct{ root string }

func NewLocalStore(root string) (*LocalStore, error) {
	if root == "" {
		return nil, ErrInvalid
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve file root: %w", err)
	}
	if err := durablefile.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create file root: %w", err)
	}
	return &LocalStore{root: absolute}, nil
}

func (s *LocalStore) path(key string) (string, error) {
	if s == nil || !storedObjectKey.MatchString(key) {
		return "", ErrInvalid
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

func (s *LocalStore) Put(ctx context.Context, key string, source io.Reader) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := durablefile.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create object directory: %w", err)
	}
	return durablefile.WithSyncedTemp(filepath.Dir(path), ".upload-*", func(temporary *os.File) error {
		if err := temporary.Chmod(0o600); err != nil {
			return err
		}
		if _, err := io.Copy(temporary, durablefile.ContextReader(ctx, source)); err != nil {
			return fmt.Errorf("write object: %w", err)
		}
		return nil
	}, func(temporary string) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("write object: %w", err)
		}
		if err := durablefile.Rename(temporary, path); err != nil {
			return fmt.Errorf("publish object: %w", err)
		}
		return nil
	}, objectWriteError)
}

func objectWriteError(stage string, err error) error {
	switch stage {
	case "create":
		return fmt.Errorf("create temporary object: %w", err)
	case "sync", "close":
		return fmt.Errorf("%s object: %w", stage, err)
	default:
		return err
	}
}

func (s *LocalStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	file, err := s.openFile(ctx, key, "open object")
	if err != nil {
		return nil, err
	}
	return file, nil
}

func (s *LocalStore) openFile(ctx context.Context, key, operation string) (*os.File, error) {
	path, err := s.path(key)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	return file, nil
}

func (s *LocalStore) OpenRange(ctx context.Context, key string, requested ByteRange) (RangeRead, error) {
	file, err := s.openFile(ctx, key, "open object range")
	if err != nil {
		return RangeRead{}, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return RangeRead{}, fmt.Errorf("stat object range: %w", err)
	}
	start, end, err := ResolveByteRange(requested, info.Size())
	if err != nil {
		_ = file.Close()
		return RangeRead{Size: info.Size()}, err
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		_ = file.Close()
		return RangeRead{}, err
	}
	return RangeRead{Body: &limitedReadCloser{Reader: io.LimitReader(file, end-start+1), Closer: file}, Start: start, End: end, Size: info.Size()}, nil
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}

func (s *LocalStore) Delete(ctx context.Context, key string) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}
