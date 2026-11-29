//go:build windows

package backup

import (
	"os"

	"golang.org/x/sys/windows"
)

// DurableRename asks Windows to complete the move on disk before returning.
func DurableRename(source, destination string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// syncOpenFlag opens an existing file to flush it. FlushFileBuffers requires
// a handle with write access on Windows.
const syncOpenFlag = os.O_RDWR

// syncDirectory is a no-op: Windows cannot flush a directory handle, and
// renames that must be durable use MOVEFILE_WRITE_THROUGH instead.
func syncDirectory(string) error { return nil }
