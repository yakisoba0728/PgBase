package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

// agedArchive packs a valid backup whose manifest records createdAt.
func agedArchive(t *testing.T, createdAt time.Time) []byte {
	t.Helper()
	directory := t.TempDir()
	makeArchiveFixture(t, directory)
	raw, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err = json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.CreatedAt = createdAt.UTC()
	if raw, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(directory, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err = Pack(context.Background(), directory, &archive); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func TestRetentionOrdersUploadedArchiveByImportTime(t *testing.T) {
	ctx := t.Context()
	manager, err := NewManager(ManagerOptions{Directory: t.TempDir(), Retention: 2,
		Create:  func(_ context.Context, path string) error { makeArchiveFixture(t, path); return nil },
		Restore: func(context.Context, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	genuine := func() Entry {
		t.Helper()
		directory := filepath.Join(t.TempDir(), "backup")
		makeArchiveFixture(t, directory)
		entry, err := manager.publish(ctx, directory, uuid.NewString(), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	first := genuine()
	second := genuine()
	imported, err := manager.Upload(ctx, bytes.NewReader(agedArchive(t, time.Now().Add(-90*24*time.Hour))))
	if err != nil {
		t.Fatal(err)
	}
	if imported.ImportedAt.IsZero() || !imported.CreatedAt.Before(first.CreatedAt) {
		t.Fatalf("imported entry=%+v", imported)
	}
	stored, err := manager.options.Repository.Get(ctx, imported.ID)
	if err != nil || !stored.ImportedAt.Equal(imported.ImportedAt) || !stored.CreatedAt.Equal(imported.CreatedAt) {
		t.Fatalf("stored import=%+v err=%v", stored, err)
	}
	// The next scheduled backup must evict the oldest genuine backup, not the
	// archive the administrator just uploaded to restore.
	third := genuine()
	entries, err := manager.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, entry := range entries {
		kept[entry.ID] = true
	}
	if len(entries) != 2 || !kept[third.ID] || !kept[imported.ID] || kept[second.ID] || kept[first.ID] {
		t.Fatalf("retained=%+v first=%s second=%s imported=%s third=%s", entries, first.ID, second.ID, imported.ID, third.ID)
	}
	// Listing still shows each archive by its original backup time.
	if entries[0].ID != third.ID || entries[1].ID != imported.ID {
		t.Fatalf("list order=%+v", entries)
	}
}

func TestEntryWithoutImportTimeKeepsItsEncoding(t *testing.T) {
	raw, err := json.Marshal(Entry{ID: "id", CreatedAt: time.Unix(0, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("importedAt")) {
		t.Fatalf("created entry encodes import time: %s", raw)
	}
}
