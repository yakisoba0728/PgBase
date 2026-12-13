package testsupport

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"
)

// TrySymlink returns false only when Windows denies the caller the privilege
// to create a symlink. Any other failure is a broken fixture.
func TrySymlink(t testing.TB, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		const privilegeNotHeld = syscall.Errno(1314) // Windows ERROR_PRIVILEGE_NOT_HELD
		if runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld) {
			return false
		}
		t.Fatal(err)
	}
	return true
}
