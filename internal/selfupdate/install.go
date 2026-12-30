package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"time"
)

// ApplyOptions contains only a task-owned target and verified downloader. It
// never opens a database or discovers a server process.
type ApplyOptions struct {
	Target        string
	StateDir      string
	Fetched       Fetched
	TrustKey      []byte
	Current       Build
	Probe         func(context.Context, string) (Build, error)
	WindowsLaunch func(WindowsHelperRequest) error
	BeforePhase   func(string) error // test-only crash/fault seam
}

// Status is the durable state exposed by `update status --json`.
type Status struct {
	Phase     string `json:"phase"`
	Current   Build  `json:"current"`
	Candidate Build  `json:"candidate,omitempty"`
	Previous  Build  `json:"previous,omitempty"`
	BackupSHA string `json:"backupSha256,omitempty"`
	Recovered bool   `json:"-"`
}

// NeedsRecovery distinguishes unfinished journal entries from idle and
// terminal states. Unknown phases must be treated as unfinished.
func (status Status) NeedsRecovery() bool {
	switch status.Phase {
	case "idle", "aborted", "rolled_back", "committed":
		return false
	default:
		return true
	}
}

// Apply downloads a signed selected artifact into the target's own directory,
// verifies it, preserves a verified backup, atomically publishes it, probes
// the canonical path, and rolls back on a failed probe.
func Apply(ctx context.Context, options ApplyOptions) (Status, error) {
	if len(options.Fetched.ManifestRaw) == 0 || len(options.Fetched.SignatureRaw) == 0 || len(options.TrustKey) != 32 || options.Fetched.Candidate.Artifact.Size <= 0 {
		return Status{}, ErrInvalidInput
	}
	state, target, release, err := lockInstallation(options.Target, options.StateDir)
	if err != nil {
		return Status{}, err
	}
	defer release()
	manifest, err := VerifyManifest(options.Fetched.ManifestRaw, options.Fetched.SignatureRaw, options.TrustKey)
	if err != nil {
		return Status{}, err
	}
	if !candidateInManifest(manifest, options.Fetched.Candidate) {
		return Status{}, ErrUntrustedManifest
	}
	if existing, err := loadJournal(state); err == nil {
		if existing.Target != filepath.Base(target) {
			return Status{}, ErrRecoveryRequired
		}
		status, recoverErr := recoverLocked(ctx, state, target, existing, options.Probe)
		if recoverErr != nil {
			return Status{}, recoverErr
		}
		if status.NeedsRecovery() {
			return status, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Status{}, err
	}
	if err = ensureRegular(target); err != nil {
		return Status{}, err
	}
	targetIdentity, err := os.Lstat(target)
	if err != nil || !validInstallationTarget(targetIdentity) {
		return Status{}, ErrInvalidInput
	}
	probe := options.Probe
	if probe == nil {
		probe = ProbeBinary
	}
	oldBuild, err := probe(ctx, target)
	if err != nil || !sameBuild(oldBuild, options.Current) {
		return Status{}, ErrProbeFailed
	}
	targetDigest, targetMode, err := fileDigestAndMode(target)
	if err != nil {
		return Status{}, ErrReplaceFailed
	}
	suffix := targetDigest[:12]
	manifestSHA, signatureSHA, err := writeEvidence(state, suffix+"-"+checksumBytes(options.Fetched.ManifestRaw), options.Fetched.ManifestRaw, options.Fetched.SignatureRaw)
	if err != nil {
		return Status{}, err
	}
	keyFingerprint := checksumBytes(options.TrustKey)
	candidateName := "." + filepath.Base(target) + ".pgbase-candidate-" + suffix
	if runtime.GOOS == "windows" {
		candidateName += ".exe"
	}
	candidatePath := filepath.Join(filepath.Dir(target), candidateName)
	if _, err = os.Lstat(candidatePath); !os.IsNotExist(err) {
		return Status{}, ErrRecoveryRequired
	}
	backupName := "backup-" + suffix
	if runtime.GOOS == "windows" {
		backupName += ".exe"
	}
	entry := journal{
		SchemaVersion: 1, CreatedAt: time.Now().UTC(),
		Target: filepath.Base(target), Candidate: candidateName, Backup: backupName,
		Old: oldBuild, New: Build{Version: options.Fetched.Candidate.Release.Version, Commit: options.Fetched.Candidate.Release.Commit, GOOS: options.Fetched.Candidate.Artifact.GOOS, GOARCH: options.Fetched.Candidate.Artifact.GOARCH, SchemaMin: strconv.FormatInt(options.Fetched.Candidate.Release.Schema.Min, 10), SchemaMax: strconv.FormatInt(options.Fetched.Candidate.Release.Schema.Max, 10)},
		OldSHA256: targetDigest, ManifestSHA256: manifestSHA, SignatureSHA256: signatureSHA, TrustFingerprint: keyFingerprint,
	}
	if err = entry.checkpoint(state, "manifest_verified", options.BeforePhase); err != nil {
		return Status{}, err
	}
	newDigest, err := options.Fetched.DownloadArtifact(ctx, candidatePath)
	if err != nil {
		return Status{}, err
	}
	if runtime.GOOS != "windows" {
		if err = os.Chmod(candidatePath, targetMode.Perm()); err != nil {
			_ = os.Remove(candidatePath)
			return Status{}, ErrReplaceFailed
		}
	}
	if err = syncFile(candidatePath); err != nil {
		_ = os.Remove(candidatePath)
		return Status{}, ErrReplaceFailed
	}
	entry.NewSHA256 = newDigest
	if err = entry.checkpoint(state, "staged", options.BeforePhase); err != nil {
		return Status{}, err
	}
	if candidateBuild, probeErr := probe(ctx, candidatePath); probeErr != nil || !sameBuild(candidateBuild, entry.New) {
		_ = os.Remove(candidatePath)
		return Status{}, ErrProbeFailed
	}
	backupPath := filepath.Join(state, entry.Backup)
	if _, statErr := os.Lstat(backupPath); os.IsNotExist(statErr) {
		if err = copyRegular(target, backupPath, targetMode.Perm(), entry.OldSHA256); err != nil {
			return Status{}, ErrReplaceFailed
		}
	} else if statErr != nil {
		return Status{}, ErrReplaceFailed
	}
	backupDigest, _, err := fileDigestAndMode(backupPath)
	if err != nil || backupDigest != entry.OldSHA256 {
		return Status{}, ErrReplaceFailed
	}
	if backupBuild, probeErr := probe(ctx, backupPath); probeErr != nil || !sameBuild(backupBuild, entry.Old) {
		return Status{}, ErrProbeFailed
	}
	if err = entry.checkpoint(state, "backup_created", options.BeforePhase); err != nil {
		return Status{}, err
	}
	if err = entry.checkpoint(state, "replacement_started", options.BeforePhase); err != nil {
		return Status{}, err
	}
	if !sameTargetIdentity(target, targetIdentity) {
		return Status{}, ErrRecoveryRequired
	}
	if runtime.GOOS == "windows" {
		if options.WindowsLaunch == nil {
			return Status{}, ErrReplaceFailed
		}
		if err = options.WindowsLaunch(WindowsHelperRequest{ParentPID: uint32(os.Getpid()), StateDir: state, Target: target, Candidate: entry.Candidate}); err != nil {
			return Status{}, ErrReplaceFailed
		}
		return statusFromJournal(entry), nil
	}
	return publishCandidate(ctx, state, target, entry, probe, options.BeforePhase)
}

// publishCandidate runs under both installation locks. The Windows helper
// enters here after checking the staged file and waiting for its parent.
func publishCandidate(ctx context.Context, state, target string, entry journal,
	probe func(context.Context, string) (Build, error), hook func(string) error,
) (Status, error) {
	candidate := filepath.Join(filepath.Dir(target), entry.Candidate)
	if err := replaceFile(candidate, target); err != nil {
		return Status{}, ErrReplaceFailed
	}
	if err := entry.checkpoint(state, "replacement_visible", hook); err != nil {
		return Status{}, err
	}
	// Only probe the installed file if it still matches the staged bytes.
	digest, _, err := fileDigestAndMode(target)
	if err == nil && digest == entry.NewSHA256 {
		if build, probeErr := probe(ctx, target); probeErr == nil && sameBuild(build, entry.New) {
			return entry.finish(state, "committed")
		}
	}
	if _, rollbackErr := rollbackLocked(ctx, state, target, entry, probe); rollbackErr != nil {
		return Status{}, rollbackErr
	}
	return Status{}, ErrProbeFailed
}

func candidateInManifest(manifest Manifest, candidate Candidate) bool {
	for _, release := range manifest.Releases {
		if !reflect.DeepEqual(release, candidate.Release) {
			continue
		}
		for _, artifact := range release.Artifacts {
			if reflect.DeepEqual(artifact, candidate.Artifact) {
				return true
			}
		}
	}
	return false
}

func statusFromJournal(entry journal) Status {
	current := entry.Old
	if entry.Phase == "committed" {
		current = entry.New
	}
	return Status{Phase: entry.Phase, Current: current, Candidate: entry.New, Previous: entry.Old, BackupSHA: entry.OldSHA256}
}

func fileDigestAndMode(path string) (string, os.FileMode, error) {
	file, err := openRegularFile(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	digest := sha256.New()
	if _, err = io.Copy(digest, file); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), info.Mode(), nil
}

func copyRegular(source, target string, mode os.FileMode, expectedDigest string) error {
	from, err := openRegularFile(source)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	return writeExclusiveAtomic(target, mode, func(destination *os.File) error {
		digest := sha256.New()
		if _, err := io.Copy(io.MultiWriter(destination, digest), from); err != nil {
			return err
		}
		if hex.EncodeToString(digest.Sum(nil)) != expectedDigest {
			return ErrReplaceFailed
		}
		return nil
	})
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
