//go:build windows

package durablefile

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Rename durably publishes a file using the platform's write-through move.
func Rename(source, destination string) error {
	return moveWriteThrough(source, destination, windows.MOVEFILE_REPLACE_EXISTING)
}

// PublishExclusive publishes a synced temporary file without replacing an
// existing destination. Windows commits the move without opening a directory
// for Sync, which would fail with access denied.
func PublishExclusive(source, destination string) error {
	return moveWriteThrough(source, destination, 0)
}

func moveWriteThrough(source, destination string, flags uint32) error {
	from, err := movePath(source)
	if err != nil {
		return err
	}
	to, err := movePath(destination)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, flags|windows.MOVEFILE_WRITE_THROUGH)
}

// Unlike os.CreateTemp, MoveFileEx receives the raw path. Use an extended
// absolute path for deep directories even if long paths are disabled on the
// host. Resolve relative components before entering the verbatim namespace.
func movePath(name string) (*uint16, error) {
	const longPath = windows.MAX_PATH - 12 // Same threshold as os.fixLongPath.
	path := filepath.FromSlash(name)
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`) ||
		(filepath.IsAbs(path) && len(path) < longPath) {
		return windows.UTF16PtrFromString(name)
	}
	absolute, err := windows.FullPath(path)
	if err != nil {
		return nil, err
	}
	if len(absolute) >= longPath {
		if unc, ok := strings.CutPrefix(absolute, `\\`); ok {
			absolute = `\\?\UNC\` + unc
		} else {
			absolute = `\\?\` + absolute
		}
	}
	return windows.UTF16PtrFromString(absolute)
}

// MkdirAll creates the destination directories before the write-through move.
func MkdirAll(path string, mode os.FileMode) error { return os.MkdirAll(path, mode) }

// SyncDirectory is a no-op on Windows. Rename and PublishExclusive use
// write-through moves because a directory handle cannot be flushed.
func SyncDirectory(string) error { return nil }
