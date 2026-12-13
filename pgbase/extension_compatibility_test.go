package pgbase

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func extensionTestExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Run the same real command on every platform without relying on /bin/echo
// or a shell. Exit before the test runner appends its own output.
func TestExtensionEcho(t *testing.T) {
	if len(os.Args) != 3 || os.Args[1] != "-test.run=^TestExtensionEcho$" {
		return
	}
	if _, err := fmt.Fprintln(os.Stdout, os.Args[2]); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

// Both names are fixture-relative, so the shell never parses the temp path.
func extensionDirectoryLink(t *testing.T, dir, name, target string) {
	t.Helper()
	link := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		// A directory junction does not require the symlink privilege.
		cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", name, filepath.FromSlash(target))
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v: %s", err, output)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
	})
}

func TestExtensionCompatibilityUsesBoundedConfiguredAdapters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("pong")) }))
	defer server.Close()
	root := t.TempDir()
	exitCode := -1
	command := extensionTestExecutable(t)
	options, err := (PocketBaseCompatibilityOptions{FilesystemRoot: root, HTTPAllowedOrigins: []string{server.URL}, Commands: map[string]string{"echo": command}, Environment: map[string]string{"VISIBLE": "yes"}, Arguments: []string{"serve"}, ProcessExit: func(code int) error { exitCode = code; return nil }}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	adapter := newExtensionHostPolicy(options)
	call := func(method, input string) json.RawMessage {
		t.Helper()
		out, err := adapter.call(context.Background(), method, json.RawMessage(input))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return out
	}
	data := base64.StdEncoding.EncodeToString([]byte("hello"))
	call("os.writeFile", `{"Path":"a.txt","Data":"`+data+`"}`)
	if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "hello" {
		t.Fatalf("file=%q err=%v", got, err)
	}
	if out := call("http.send", `{"URL":"`+server.URL+`"}`); !json.Valid(out) {
		t.Fatalf("http=%s", out)
	}
	out := call("os.cmd", `{"name":"echo","args":["-test.run=^TestExtensionEcho$","bounded"]}`)
	var result struct {
		Success bool   `json:"success"`
		Output  []byte `json:"output"`
	}
	if err := json.Unmarshal(out, &result); err != nil || !result.Success || string(result.Output) != "bounded\n" {
		t.Fatalf("command=%s", out)
	}
	call("os.exit", `{"code":7}`)
	if exitCode != 7 {
		t.Fatalf("exit=%d", exitCode)
	}
	if _, err := adapter.call(context.Background(), "os.readFile", json.RawMessage(`{"path":"../escape"}`)); err == nil {
		t.Fatal("path escape accepted")
	}
	if _, err := adapter.call(context.Background(), "http.send", json.RawMessage(`{"url":"https://example.com"}`)); err == nil {
		t.Fatal("unlisted origin accepted")
	}
}

func TestExtensionCompatibilityProcessControlDefaultsToDenied(t *testing.T) {
	adapter := newExtensionHostPolicy(PocketBaseCompatibilityOptions{})
	if _, err := adapter.call(context.Background(), "os.exit", json.RawMessage(`{"code":0}`)); err == nil {
		t.Fatal("process exit accepted without callback")
	}
}

func TestExtensionCompatibilityGlobIsRooted(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "root [dev]"), filepath.Join(base, "outside")
	for _, dir := range []string{root, outside, filepath.Join(root, "nested")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "one.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "two.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	extensionDirectoryLink(t, root, "escape", "../outside")
	options, err := (PocketBaseCompatibilityOptions{FilesystemRoot: root}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	adapter := newExtensionHostPolicy(options)
	for pattern, want := range map[string]string{
		"one.txt":          "one.txt",
		"*.txt":            "one.txt",
		"nested/t?o.txt":   "nested/two.txt",
		"nest*/[tu]wo.txt": "nested/two.txt",
	} {
		raw, err := adapter.call(context.Background(), "os.glob", json.RawMessage(`{"path":"`+pattern+`"}`))
		if err != nil {
			t.Fatalf("glob %q: %v", pattern, err)
		}
		var got []string
		if err := json.Unmarshal(raw, &got); err != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("glob %q=%s err=%v", pattern, raw, err)
		}
	}
	if raw, err := adapter.call(t.Context(), "os.glob", json.RawMessage(`{"path":"missing/*.txt"}`)); err != nil || string(raw) != "[]" {
		t.Fatalf("glob without matches=%s err=%v", raw, err)
	}
	if _, err := adapter.call(t.Context(), "os.glob", json.RawMessage(`{"path":"nested/["}`)); err == nil {
		t.Fatal("glob accepted a malformed pattern")
	}
	for _, pattern := range []string{"../*.txt", "escape/*.txt", "esc*/*.txt"} {
		if _, err := adapter.call(context.Background(), "os.glob", json.RawMessage(`{"path":"`+pattern+`"}`)); err == nil {
			t.Fatalf("glob %q escaped root", pattern)
		}
	}
}
