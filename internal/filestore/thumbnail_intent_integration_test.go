//go:build integration

package filestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"image"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

// thumbnailPutHookStore runs hook just before a thumbnail is written.
type thumbnailPutHookStore struct {
	ObjectStore
	hook func(key string) error
	keys []string
}

func (s *thumbnailPutHookStore) Put(ctx context.Context, key string, body io.Reader) error {
	if strings.HasPrefix(key, "thumbnails/") {
		s.keys = append(s.keys, key)
		if err := s.hook(key); err != nil {
			return err
		}
	}
	return s.ObjectStore.Put(ctx, key, body)
}

func uploadThumbnailFixture(t *testing.T, service *Service, existing File, principal identity.Subject) error {
	t.Helper()
	var body bytes.Buffer
	if err := png.Encode(&body, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	data := body.Bytes()
	_, err := service.Upload(t.Context(), principal, Upload{
		CollectionID: existing.CollectionID, RecordID: existing.RecordID, Field: existing.Field,
		Filename: "second.png", ContentType: "image/png", Size: int64(len(data)),
		SHA256: sha256.Sum256(data), Body: bytes.NewReader(data),
	})
	return err
}

func TestUploadRecordsThumbnailKeyBeforeWritingIt(t *testing.T) {
	pool, service, existing, principal, store := newClosureFile(t, "attachment")
	hooked := &thumbnailPutHookStore{ObjectStore: store}
	hooked.hook = func(key string) error {
		var status string
		err := pool.QueryRow(t.Context(), `select status from pgbase_meta.record_files where thumbnail_object_key=$1`, key).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("thumbnail %s written before any row recorded it", key)
			return nil
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			t.Errorf("thumbnail row status=%q before write, want pending", status)
		}
		return nil
	}
	service.objects = hooked
	if err := uploadThumbnailFixture(t, service, existing, principal); err != nil {
		t.Fatal(err)
	}
	if len(hooked.keys) != 1 {
		t.Fatalf("thumbnail writes = %v", hooked.keys)
	}
}

func TestSweptUploadQueuesItsThumbnail(t *testing.T) {
	pool, service, existing, principal, store := newClosureFile(t, "attachment")
	hooked := &thumbnailPutHookStore{ObjectStore: store}
	// The sweeper flips the pending row while the thumbnail is being written,
	// as it does for an upload that outlives the pending window.
	hooked.hook = func(string) error {
		_, err := service.SweepPending(t.Context(), time.Now().Add(time.Hour), 1000)
		return err
	}
	service.objects = hooked
	if err := uploadThumbnailFixture(t, service, existing, principal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("upload after sweep error = %v, want ErrNotFound", err)
	}
	if len(hooked.keys) != 1 {
		t.Fatalf("thumbnail writes = %v", hooked.keys)
	}
	for {
		worked, err := service.DrainOne(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	if reader, err := store.Open(t.Context(), hooked.keys[0]); !errors.Is(err, ErrNotFound) {
		if reader != nil {
			_ = reader.Close()
		}
		t.Fatalf("swept upload leaked its thumbnail: %v", err)
	}
	var queued bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from pgbase_meta.file_object_deletions where object_key=$1)`, hooked.keys[0]).Scan(&queued); err != nil || queued {
		t.Fatalf("thumbnail intent remains queued=%v err=%v", queued, err)
	}
}

func TestFailedUploadQueuesThumbnailOfAlreadyDeletedRow(t *testing.T) {
	pool, service, existing, principal, store := newClosureFile(t, "attachment")
	hooked := &thumbnailPutHookStore{ObjectStore: store}
	// A plain deletion that does not queue the upload's keys: only failUpload
	// still knows the thumbnail it is about to write.
	hooked.hook = func(string) error {
		_, err := pool.Exec(t.Context(), `update pgbase_meta.record_files set status='deleted',deleted_at=now(),thumbnail_object_key=null where filename='second.png' and status='pending'`)
		return err
	}
	service.objects = hooked
	if err := uploadThumbnailFixture(t, service, existing, principal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("upload after deletion error = %v, want ErrNotFound", err)
	}
	if reader, err := store.Open(t.Context(), hooked.keys[0]); !errors.Is(err, ErrNotFound) {
		if reader != nil {
			_ = reader.Close()
		}
		t.Fatalf("failed upload leaked its thumbnail: %v", err)
	}
}
