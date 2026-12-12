package testsupport

import (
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
	bash := "bash"
	if git, err := exec.LookPath("git"); err == nil {
		candidate := filepath.Join(filepath.Dir(git), "..", "usr", "bin", "bash.exe")
		if path, err := exec.LookPath(candidate); err == nil {
			bash = path
		}
	}
	// jq.exe emits CRLF by default. Bash command substitution removes LF
	// only, leaving a stray CR in digests and version labels.
	const run = `export PATH="/usr/bin:$PATH"
if [[ -n "$PGBASE_TEST_BIN" ]]; then
  export PATH="$(cygpath -u "$PGBASE_TEST_BIN"):$PATH"
fi
jq() { command jq --binary "$@"; }
source "$0" "$@"`
	return exec.Command(bash, append([]string{"-c", run, filepath.ToSlash(script)}, args...)...)
}

// BashTestBin places test doubles before the shell's own tools. On Windows
// the shell must translate the directory before adding it to its POSIX PATH.
func BashTestBin(dir string) string {
	if runtime.GOOS == "windows" {
		return "PGBASE_TEST_BIN=" + dir
	}
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}
