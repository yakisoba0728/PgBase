package testsupport

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// BashCommand runs a repository script with the test's PATH, including any
// fake commands in front of the real ones.
func BashCommand(script string, args ...string) *exec.Cmd {
	if runtime.GOOS != "windows" {
		return exec.Command("bash", append([]string{script}, args...)...)
	}

	// System32\bash.exe invokes WSL, which cannot use the Windows fixture
	// paths or PATH. Invoke Git for Windows' MSYS shell directly so that its
	// launcher does not put the real curl ahead of a test double.
	git, err := exec.LookPath("git")
	if err != nil {
		return &exec.Cmd{Err: err}
	}
	bash, err := gitBashPath(git)
	if err != nil {
		return &exec.Cmd{Err: err}
	}
	// jq.exe emits CRLF by default. Bash command substitution removes LF
	// only, leaving a stray CR in digests and version labels.
	const run = `export PATH="/usr/bin:$PATH"
if [[ -n "$PGBASE_TEST_BIN" ]]; then
  test_bin="$(cygpath -u "$PGBASE_TEST_BIN")" || exit 1
  [[ -n "$test_bin" && -d "$test_bin" ]] || exit 1
  export PATH="$test_bin:$PATH"
fi
jq() { command jq --binary "$@"; }
source "$0" "$@"`
	return exec.Command(bash, append([]string{"-c", run, filepath.ToSlash(script)}, args...)...)
}

// PowerShell usually finds Git/cmd/git.exe, whereas a Git Bash session
// can find Git/mingw64/bin/git.exe. Both use the same MSYS installation.
func gitBashPath(git string) (string, error) {
	parent := filepath.Dir(filepath.Dir(git))
	for _, root := range []string{parent, filepath.Dir(parent)} {
		bash := filepath.Join(root, "usr", "bin", "bash.exe")
		if info, err := os.Stat(bash); err == nil && info.Mode().IsRegular() {
			return bash, nil
		}
	}
	return "", errors.New("cannot find Git for Windows usr/bin/bash.exe")
}

// BashTestBin places test doubles before the shell's own tools. On Windows
// the shell must translate the directory before adding it to its POSIX PATH.
func BashTestBin(dir string) string {
	if runtime.GOOS == "windows" {
		return "PGBASE_TEST_BIN=" + dir
	}
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}
