package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/yakisoba0728/PgBase/tests/testsupport"
)

// Exercise the same filter even when the host cannot create native symlinks.
func TestMessageFileFilter(t *testing.T) {
	files := fstest.MapFS{
		"message.txt": {},
		"linked.txt":  {Mode: os.ModeSymlink, Data: []byte("message.txt")},
		"folder.txt":  {Mode: os.ModeDir},
		"other.log":   {},
	}
	entries, err := files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if isMessageFile(entry) != (entry.Name() == "message.txt") {
			t.Errorf("unexpected message selection for %s", entry.Name())
		}
	}
}

func TestMessagesListsOnlyInboxTextFiles(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "message.txt"), []byte("safe message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "debug.log"), []byte("other text"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("outside inbox secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !testsupport.TrySymlink(t, secret, filepath.Join(directory, "linked.txt")) {
		t.Log("native symlink unavailable, link filtering covered by TestMessageFileFilter")
	}

	request := httptest.NewRequest(http.MethodGet, "/messages", nil)
	response := httptest.NewRecorder()
	(&mailInbox{directory: directory}).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
	var messages []string
	if err := json.Unmarshal(response.Body.Bytes(), &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0] != "safe message" {
		t.Fatalf("messages=%q", messages)
	}
}
