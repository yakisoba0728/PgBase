package selfupdate

import (
	"os"
	"path/filepath"
)

// Every mutating operation takes the state lock first and releases it last.
// ReadStatus deliberately validates paths without creating or locking state.
func lockInstallation(target, stateDir string) (string, string, func(), error) {
	state, canonical, lock, err := prepareInstallation(target, stateDir)
	if err != nil {
		return "", "", nil, err
	}
	release, err := acquireInstallationLocks(lock, canonical)
	if err != nil {
		return "", "", nil, err
	}
	return state, canonical, release, nil
}

// acquireInstallationLocks takes ownership of lock, including on failure.
func acquireInstallationLocks(lock *os.File, target string) (func(), error) {
	if err := acquireLock(lock); err != nil {
		_ = lock.Close()
		return nil, err
	}
	releaseState := func() {
		_ = releaseLock(lock)
		_ = lock.Close()
	}
	executableLock, err := acquireUpdateExecutableLock(target)
	if err != nil {
		releaseState()
		return nil, err
	}
	return func() {
		_ = closeExecutableLock(executableLock)
		releaseState()
	}, nil
}

func prepareInstallation(target, stateDir string) (string, string, *os.File, error) {
	state, canonical, err := validateInstallation(target, stateDir, true)
	if err != nil {
		return "", "", nil, err
	}
	lock, err := openStateLock(filepath.Join(state, "lock"))
	if err != nil {
		return "", "", nil, err
	}
	return state, canonical, lock, nil
}

func openStateLock(path string) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		if !validPrivateStateFile(lock) {
			_ = lock.Close()
			return nil, ErrInvalidInput
		}
		return lock, nil
	}
	if !os.IsExist(err) {
		return nil, ErrReplaceFailed
	}
	lock, err = openExistingRegularFile(path, os.O_RDWR)
	if err != nil {
		return nil, ErrInvalidInput
	}
	if !validPrivateStateFile(lock) {
		_ = lock.Close()
		return nil, ErrInvalidInput
	}
	return lock, nil
}

func validateInstallation(target, stateDir string, createState bool) (string, string, error) {
	if !filepath.IsAbs(target) || !filepath.IsAbs(stateDir) {
		return "", "", ErrInvalidInput
	}
	// Check the requested leaf before resolving the macOS /var -> /private/var
	// alias. A user-visible executable symlink is rejected, while filesystem
	// canonicalization of its containing volume remains supported.
	if err := ensureRegular(target); err != nil {
		return "", "", err
	}
	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", "", ErrInvalidInput
	}
	if err = ensureRegular(canonical); err != nil {
		return "", "", err
	}
	targetInfo, targetErr := os.Lstat(canonical)
	if targetErr != nil || !validInstallationTarget(targetInfo) || !validPathSecurity(canonical) {
		return "", "", ErrInvalidInput
	}
	directory := filepath.Dir(canonical)
	directoryInfo, statErr := os.Lstat(directory)
	if statErr != nil || !directoryInfo.IsDir() || directoryInfo.Mode()&os.ModeSymlink != 0 || !validInstallationDirectory(directoryInfo) || !validPathSecurity(directory) {
		return "", "", ErrInvalidInput
	}
	requestedParent, err := os.Stat(filepath.Dir(stateDir))
	if err != nil || !os.SameFile(requestedParent, directoryInfo) || filepath.Base(stateDir) == "." || filepath.Base(stateDir) == string(filepath.Separator) {
		return "", "", ErrInvalidInput
	}
	stateDir = filepath.Join(directory, filepath.Base(stateDir))
	info, err := os.Lstat(stateDir)
	if os.IsNotExist(err) {
		if !createState {
			return stateDir, canonical, nil
		}
		if err = os.Mkdir(stateDir, 0700); err != nil {
			return "", "", ErrReplaceFailed
		}
	} else if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !validPrivateStateDirectory(info) || !validPathSecurity(stateDir) {
		return "", "", ErrInvalidInput
	}
	if !validPathSecurity(stateDir) {
		return "", "", ErrInvalidInput
	}
	return stateDir, canonical, nil
}

func sameTargetIdentity(path string, expected os.FileInfo) bool {
	current, err := os.Lstat(path)
	return err == nil && current.Mode().IsRegular() && current.Mode()&os.ModeSymlink == 0 && os.SameFile(expected, current)
}

func ensureRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidInput
	}
	return nil
}
