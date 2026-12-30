package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckpointWriteFailureDoesNotAdvanceOrInvokeHook(t *testing.T) {
	state := filepath.Join(t.TempDir(), "missing")
	entry := journal{Phase: "staged"}
	err := entry.checkpoint(state, "backup_created", func(string) error {
		t.Fatal("hook ran before a successful journal write")
		return nil
	})
	if !errors.Is(err, ErrReplaceFailed) || entry.Phase != "staged" {
		t.Fatalf("phase=%q error=%v", entry.Phase, err)
	}
}

func TestPublicationVerifiesBytesBeforeProbingAndRestoresOnFailure(t *testing.T) {
	const oldBytes, newBytes = "previous", "candidate"
	for _, tc := range []struct {
		name, staged, wantContents, wantPhase string
		wantErr                               error
	}{
		{"success", newBytes, newBytes, "committed", nil},
		{"digest mismatch", "unexpected", oldBytes, "rolled_back", ErrProbeFailed},
		{"probe failure", newBytes, oldBytes, "rolled_back", ErrProbeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "state")
			if err := os.Mkdir(state, 0o700); err != nil {
				t.Fatal(err)
			}
			entry := journal{
				SchemaVersion: 1, Phase: "replacement_started", Target: "pgbase", Candidate: ".candidate", Backup: "backup",
				Old: Build{Version: "v1.0.0"}, New: Build{Version: "v2.0.0"},
				OldSHA256: checksumBytes([]byte(oldBytes)), NewSHA256: checksumBytes([]byte(newBytes)),
				ManifestSHA256: checksumBytes([]byte("manifest")), SignatureSHA256: checksumBytes([]byte("signature")),
				TrustFingerprint: checksumBytes([]byte("trust")),
			}
			target := filepath.Join(root, entry.Target)
			for path, contents := range map[string]string{
				target: oldBytes, filepath.Join(root, entry.Candidate): tc.staged,
				filepath.Join(state, entry.Backup): oldBytes,
			} {
				if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var visible bool
			hook := func(phase string) error {
				onDisk, err := loadJournal(state)
				if err != nil || phase != "replacement_visible" || onDisk.Phase != phase {
					t.Fatalf("hook=%q on disk=%q error=%v", phase, onDisk.Phase, err)
				}
				visible = true
				return nil
			}
			probe := func(_ context.Context, path string) (Build, error) {
				if !visible {
					t.Fatal("probe ran before publication checkpoint")
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				switch string(data) {
				case oldBytes:
					return entry.Old, nil
				case newBytes:
					if tc.wantErr != nil {
						return Build{}, ErrProbeFailed
					}
					return entry.New, nil
				default:
					t.Fatal("attempted to probe bytes that failed verification")
					return Build{}, ErrProbeFailed
				}
			}
			status, err := publishCandidate(context.Background(), state, target, entry, probe, hook)
			if !errors.Is(err, tc.wantErr) || !visible {
				t.Fatalf("visible=%v error=%v, want %v", visible, err, tc.wantErr)
			}
			if err == nil && (status.Current.Version != entry.New.Version || status.NeedsRecovery()) {
				t.Fatalf("committed status=%+v", status)
			}
			onDisk, err := loadJournal(state)
			if err != nil || onDisk.Phase != tc.wantPhase || statusFromJournal(onDisk).NeedsRecovery() {
				t.Fatalf("phase=%q error=%v", onDisk.Phase, err)
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != tc.wantContents {
				t.Fatalf("target=%q error=%v", got, err)
			}
		})
	}
}

func TestNeedsRecoveryRejectsUnknownAndInProgressPhases(t *testing.T) {
	for _, phase := range []string{"", "future", "staged", "backup_created", "replacement_started", "replacement_visible", "rollback_started"} {
		if !(Status{Phase: phase}).NeedsRecovery() {
			t.Errorf("unfinished phase %q was accepted", phase)
		}
	}
	for _, phase := range []string{"idle", "aborted", "rolled_back", "committed"} {
		if (Status{Phase: phase}).NeedsRecovery() {
			t.Errorf("settled phase %q requires recovery", phase)
		}
	}
}
