package filestore

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
)

type downloadBody struct {
	io.Reader
	closes int
}

func (b *downloadBody) Close() error { b.closes++; return nil }

type downloadStore struct {
	ObjectStore
	body, prefix *downloadBody
	keys         []string
	rangeErr     error
}

func (s *downloadStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	s.keys = append(s.keys, key)
	return s.body, nil
}
func (s *downloadStore) OpenRange(_ context.Context, key string, requested ByteRange) (RangeRead, error) {
	s.keys = append(s.keys, key)
	if s.rangeErr != nil {
		return RangeRead{Size: 65}, s.rangeErr
	}
	if requested == (ByteRange{Start: 0, End: 511}) {
		return RangeRead{Body: s.prefix}, nil
	}
	return RangeRead{Body: s.body}, nil
}

func TestAuthorizedDownloadsKeepHookAndBodyOwnershipTogether(t *testing.T) {
	wantErr := errors.New("prefix read error")
	for _, name := range []string{"full", "range", "thumbnail", "prefix failure", "unsatisfiable", "absent thumbnail"} {
		t.Run(name, func(t *testing.T) {
			store := &downloadStore{body: &downloadBody{Reader: strings.NewReader("body")}, prefix: &downloadBody{Reader: strings.NewReader("prefix")}}
			registry := &lifecycle.Registry{}
			var outcomes []error
			_, err := registry.On("file.download", lifecycle.Hook{After: func(_ context.Context, event *lifecycle.Event) { outcomes = append(outcomes, event.Err) }})
			if err != nil {
				t.Fatal(err)
			}
			s := &Service{objects: store, options: Options{Hooks: registry}}
			file := File{ObjectKey: "original", ThumbnailKey: "thumb"}
			principal := identity.Subject{Kind: identity.Anonymous}
			variant := Original
			switch name {
			case "thumbnail":
				variant = Thumbnail
			case "absent thumbnail":
				variant = Thumbnail
				file.ThumbnailKey = ""
			case "prefix failure":
				variant = Thumbnail
				store.prefix.Reader = failingReadCloser{wantErr}
			case "unsatisfiable":
				store.rangeErr = ErrRangeNotSatisfiable
			}
			var result RangeRead
			if name == "full" {
				_, result.Body, err = s.openAuthorizedObject(t.Context(), file, principal, variant)
			} else {
				_, result, err = s.openAuthorizedRange(t.Context(), file, principal, variant, ByteRange{Start: 2, End: 5})
			}
			switch name {
			case "absent thumbnail":
				if !errors.Is(err, ErrNotFound) || len(store.keys) != 0 || len(outcomes) != 0 {
					t.Fatalf("missing thumbnail triggered download, keys=%v events=%v error=%v", store.keys, outcomes, err)
				}
				return
			case "unsatisfiable":
				if !errors.Is(err, ErrRangeNotSatisfiable) || result.Size != 65 || len(outcomes) != 1 || !errors.Is(outcomes[0], err) {
					t.Fatalf("range=%+v outcomes=%v err=%v", result, outcomes, err)
				}
				return
			case "prefix failure":
				if !errors.Is(err, wantErr) || store.body.closes != 1 || store.prefix.closes != 1 || len(outcomes) != 1 || !errors.Is(outcomes[0], err) {
					t.Fatalf("closes=%d,%d outcomes=%v err=%v", store.body.closes, store.prefix.closes, outcomes, err)
				}
				return
			}
			if err != nil || len(outcomes) != 0 {
				t.Fatalf("premature completion: %v, %v", outcomes, err)
			}
			if name == "thumbnail" {
				if string(result.Prefix) != "prefix" || store.prefix.closes != 1 || strings.Join(store.keys, ",") != "thumb,thumb" {
					t.Fatalf("prefix=%q keys=%v closes=%d", result.Prefix, store.keys, store.prefix.closes)
				}
			} else if strings.Join(store.keys, ",") != "original" {
				t.Fatalf("keys=%v", store.keys)
			}
			if _, err := io.ReadAll(result.Body); err != nil {
				t.Fatal(err)
			}
			if err := result.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if store.body.closes != 1 || len(outcomes) != 1 || outcomes[0] != nil {
				t.Fatalf("closes=%d outcomes=%v", store.body.closes, outcomes)
			}
		})
	}
}
