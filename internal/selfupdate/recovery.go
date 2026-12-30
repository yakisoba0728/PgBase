package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// Rollback explicitly restores the verified original backup. It never makes a
// database decision; callers must keep schema compatibility separate.
func Rollback(ctx context.Context, target, stateDir string, probe func(context.Context, string) (Build, error)) (Status, error) {
	state, canonical, release, err := lockInstallation(target, stateDir)
	if err != nil {
		return Status{}, err
	}
	defer release()
	entry, err := loadJournal(state)
	if err != nil {
		return Status{}, ErrRecoveryRequired
	}
	if entry.Target != filepath.Base(canonical) {
		return Status{}, ErrRecoveryRequired
	}
	if entry.Phase != "committed" {
		return recoverLocked(ctx, state, canonical, entry, probe)
	}
	return rollbackLocked(ctx, state, canonical, entry, probe)
}

func Recover(ctx context.Context, target, stateDir string, probe func(context.Context, string) (Build, error)) (Status, error) {
	state, canonical, release, err := lockInstallation(target, stateDir)
	if err != nil {
		return Status{}, err
	}
	defer release()
	entry, err := loadJournal(state)
	if errors.Is(err, os.ErrNotExist) {
		return Status{Phase: "idle"}, nil
	}
	if err != nil || entry.Target != filepath.Base(canonical) {
		return Status{}, ErrRecoveryRequired
	}
	status, err := recoverLocked(ctx, state, canonical, entry, probe)
	if err == nil {
		status.Recovered = statusFromJournal(entry).NeedsRecovery()
	}
	return status, err
}

// ReadStatus is mutation-free and intentionally does not take an updater lock.
func ReadStatus(target, stateDir string) (Status, error) {
	state, canonical, err := validateInstallation(target, stateDir, false)
	if err != nil {
		return Status{}, err
	}
	entry, err := loadJournal(state)
	if errors.Is(err, os.ErrNotExist) {
		return Status{Phase: "idle", Current: Build{}}, nil
	}
	if err != nil {
		return Status{}, err
	}
	if entry.Target != filepath.Base(canonical) {
		return Status{}, ErrRecoveryRequired
	}
	status := statusFromJournal(entry)
	if current, probeErr := ProbeBinary(context.Background(), canonical); probeErr == nil {
		status.Current = current
	}
	return status, nil
}

func recoverLocked(ctx context.Context, state, target string, entry journal, probe func(context.Context, string) (Build, error)) (Status, error) {
	if probe == nil {
		probe = ProbeBinary
	}
	switch entry.Phase {
	case "committed", "rolled_back", "aborted":
		return statusFromJournal(entry), nil
	case "manifest_verified", "staged", "backup_created":
		_ = os.Remove(filepath.Join(filepath.Dir(target), entry.Candidate))
		return entry.finish(state, "aborted")
	case "replacement_started", "replacement_visible":
		digest, _, err := fileDigestAndMode(target)
		if err == nil && digest == entry.NewSHA256 {
			if current, probeErr := probe(ctx, target); probeErr == nil && sameBuild(current, entry.New) {
				return entry.finish(state, "committed")
			}
			return rollbackLocked(ctx, state, target, entry, probe)
		}
		if err == nil && digest == entry.OldSHA256 {
			_ = os.Remove(filepath.Join(filepath.Dir(target), entry.Candidate))
			return entry.finish(state, "rolled_back")
		}
		return Status{}, ErrRecoveryRequired
	case "rollback_started":
		return recoverRollbackStarted(ctx, state, target, entry, probe)
	default:
		return Status{}, ErrRecoveryRequired
	}
}

// recoverRollbackStarted handles a crash at every rollback publication edge.
// The target is either still the verified new binary (retry after removing a
// verified rollback stage) or already the verified old binary (finish only
// the durable journal transition). Any third state is intentionally retained
// for operator recovery.
func recoverRollbackStarted(ctx context.Context, state, target string, entry journal, probe func(context.Context, string) (Build, error)) (Status, error) {
	digest, _, err := fileDigestAndMode(target)
	if err != nil {
		return Status{}, ErrRecoveryRequired
	}
	if digest == entry.OldSHA256 {
		if restored, probeErr := probe(ctx, target); probeErr != nil || !sameBuild(restored, entry.Old) {
			return Status{}, ErrRollbackFailed
		}
		return entry.finish(state, "rolled_back")
	}
	if digest != entry.NewSHA256 {
		return Status{}, ErrRecoveryRequired
	}
	stage := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".pgbase-rollback")
	if err = removeVerifiedRollbackStage(stage, entry.OldSHA256); err != nil {
		return Status{}, err
	}
	return rollbackLocked(ctx, state, target, entry, probe)
}

func removeVerifiedRollbackStage(path, expectedDigest string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrRecoveryRequired
	}
	digest, _, err := fileDigestAndMode(path)
	if err != nil || digest != expectedDigest {
		return ErrRecoveryRequired
	}
	if err = os.Remove(path); err != nil {
		return ErrRecoveryRequired
	}
	return nil
}

func rollbackLocked(ctx context.Context, state, target string, entry journal, probe func(context.Context, string) (Build, error)) (Status, error) {
	if probe == nil {
		probe = ProbeBinary
	}
	backup := filepath.Join(state, entry.Backup)
	digest, mode, err := fileDigestAndMode(backup)
	if err != nil || digest != entry.OldSHA256 || !mode.IsRegular() {
		return Status{}, ErrRollbackFailed
	}
	if original, err := probe(ctx, backup); err != nil || !sameBuild(original, entry.Old) {
		return Status{}, ErrRollbackFailed
	}
	if err = entry.checkpoint(state, "rollback_started", nil); err != nil {
		return Status{}, err
	}
	stage := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".pgbase-rollback")
	if _, statErr := os.Lstat(stage); !os.IsNotExist(statErr) {
		return Status{}, ErrRollbackFailed
	}
	if err = copyRegular(backup, stage, mode.Perm(), entry.OldSHA256); err != nil {
		return Status{}, ErrRollbackFailed
	}
	if err = replaceFile(stage, target); err != nil {
		_ = os.Remove(stage)
		return Status{}, ErrRollbackFailed
	}
	if restored, probeErr := probe(ctx, target); probeErr != nil || !sameBuild(restored, entry.Old) {
		return Status{}, ErrRollbackFailed
	}
	return entry.finish(state, "rolled_back")
}
