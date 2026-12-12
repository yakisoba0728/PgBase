//go:build windows

package durablefile

import (
	"os"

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
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, flags|windows.MOVEFILE_WRITE_THROUGH)
}

// MkdirAll creates the destination directories before the write-through move.
func MkdirAll(path string, mode os.FileMode) error { return os.MkdirAll(path, mode) }
