//go:build windows

package durablefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMovePathHandlesWindowsNamespaces(t *testing.T) {
	tail := strings.Repeat(`deep folder\`, 25) + "receipt.json"
	for _, test := range []struct{ name, want string }{
		{`C:\data\short.json`, `C:\data\short.json`},
		{`C:\data\temp\..\` + tail, `\\?\C:\data\` + tail},
		{`\\server\share\` + tail, `\\?\UNC\server\share\` + tail},
		{`\\?\C:\` + tail, `\\?\C:\` + tail},
		{`\\.\C:\` + tail, `\\.\C:\` + tail},
	} {
		value, err := movePath(test.name)
		if err != nil {
			t.Fatal(err)
		}
		if got := windows.UTF16PtrToString(value); got != test.want {
			t.Errorf("movePath(%q) = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestWindowsPublicationUnderDeepDirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	directory := strings.Repeat(`deep folder\`, 25)
	if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(directory, "temporary")
	target := filepath.Join(directory, "기록.json")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, source), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	if err := PublishExclusive(source, target); err != nil {
		t.Fatal(err)
	}
	write("second")
	if err := PublishExclusive(source, target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("exclusive move to existing target: %v", err)
	}
	if err := Rename(source, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, target)); err != nil || string(got) != "second" {
		t.Fatalf("replaced content = %q, %v", got, err)
	}
}
