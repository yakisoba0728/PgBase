package testsupport

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBashCommandPreservesTestBinArgumentsAndExitStatus(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "test tools")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// Shadow a harmless MSYS tool and verify that its real implementation
	// never wins over the fixture, even when the test directory has spaces.
	if err := os.WriteFile(filepath.Join(bin, "basename"), []byte("#!/usr/bin/env bash\nprintf 'fixture=%s' \"$1\"\nexit 17\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "run fixture.sh")
	if err := os.WriteFile(script, []byte("basename \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	command := BashCommand(script, "two words")
	command.Env = append(os.Environ(), BashTestBin(bin))
	output, err := command.CombinedOutput()
	var failed *exec.ExitError
	if !errors.As(err, &failed) || failed.ExitCode() != 17 || string(output) != "fixture=two words" {
		t.Fatalf("BashCommand output %q, error %v", output, err)
	}
}

func TestGitBashPathFindsMSYSFromEitherGitLayout(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Git for Windows")
	want := filepath.Join(root, "usr", "bin", "bash.exe")
	if _, err := gitBashPath(filepath.Join(root, "cmd", "git.exe")); err == nil {
		t.Fatal("missing MSYS installation silently selected another shell")
	}
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"cmd", "bin", "mingw64/bin", "usr/bin"} {
		got, err := gitBashPath(filepath.Join(root, dir, "git.exe"))
		if err != nil || got != want {
			t.Errorf("git in %s: got %q, %v, want %q", dir, got, err, want)
		}
	}
}
