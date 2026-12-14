package publicsite

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"

	"github.com/yakisoba0728/PgBase/tests/testsupport"
)

func newTestHandler(t *testing.T, root string, spa bool) *Handler {
	t.Helper()
	h, err := New(root, spa)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func TestHandlerServesAssetsAndSPAWithoutServingMissingAssets(t *testing.T) {
	root := t.TempDir()
	writeSiteFile(t, root, "index.html", "<html>app</html>")
	writeSiteFile(t, root, "assets/app-01234567.js", "console.log(1)")
	h := newTestHandler(t, root, true)
	for _, test := range []struct {
		method, target string
		status         int
		body           string
		cache          string
	}{
		{http.MethodGet, "/assets/app-01234567.js", http.StatusOK, "console.log(1)", "public, max-age=31536000, immutable"},
		{http.MethodHead, "/assets/app-01234567.js", http.StatusOK, "", "public, max-age=31536000, immutable"},
		{http.MethodGet, "/dashboard/items/1", http.StatusOK, "<html>app</html>", "no-cache"},
		{http.MethodGet, "/assets/missing.js", http.StatusNotFound, "404 page not found\n", ""},
		{http.MethodGet, "/missing.css", http.StatusNotFound, "404 page not found\n", ""},
		{http.MethodPost, "/dashboard", http.StatusMethodNotAllowed, "Method not allowed\n", ""},
	} {
		t.Run(test.method+test.target, func(t *testing.T) {
			response := httptest.NewRecorder()
			h.ServeHTTP(response, httptest.NewRequest(test.method, test.target, nil))
			if response.Code != test.status || response.Body.String() != test.body || response.Header().Get("Cache-Control") != test.cache {
				t.Fatalf("status=%d body=%q cache=%q", response.Code, response.Body.String(), response.Header().Get("Cache-Control"))
			}
			if test.status == http.StatusOK && response.Header().Get("Content-Security-Policy") != contentSecurityPolicy {
				t.Fatalf("CSP=%q", response.Header().Get("Content-Security-Policy"))
			}
		})
	}
}

// Only bundler content hashes are cached for a year. Hyphenated page and icon
// names must revalidate, or an updated page stays stale for up to a year.
func TestImmutableAssetRecognizesOnlyContentHashes(t *testing.T) {
	for name, want := range map[string]bool{
		"assets/app-01234567.js":          true,
		"assets/index-BxQ3k9aZ.css":       true,
		"assets/index-B-x3_k9a.js":        false,
		"assets/index-Bx3_k9aZ.js":        true,
		"assets/app.a1b2c3d4.js":          true,
		"assets/vendor-react-9f8e7d6c.js": true,
		"terms-of-service.html":           false,
		"getting-started-guide.html":      false,
		"about-our-company.html":          false,
		"apple-touch-icon.png":            false,
		"site-manifest.webmanifest":       false,
		"hero-background.jpg":             false,
		"Hero-Background.jpg":             false,
		"data-01234567.json":              false,
		"build-01234567.html":             false,
		"jquery-3.7.1.min.js":             false,
		"index.html":                      false,
		"app-01234567":                    false,
		"hero-image-v2.webp":              false,
		"team-photo-2024.jpg":             false,
		"banner-summer-2025.jpg":          false,
		"report-2024-final.pdf":           false,
		"android-chrome-192x192.png":      false,
		"apple-touch-icon-180x180.png":    false,
		"photos/summer-2025-beach.jpg":    false,
		"01234567.js":                     false,
	} {
		if got := immutableAsset(name); got != want {
			t.Fatalf("immutableAsset(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestHandlerRevalidatesHyphenatedPages(t *testing.T) {
	root := t.TempDir()
	names := []string{"terms-of-service.html", "hero-image-v2.webp", "team-photo-2024.jpg", "android-chrome-192x192.png"}
	for _, name := range names {
		writeSiteFile(t, root, name, "content")
	}
	h := newTestHandler(t, root, false)
	for _, name := range names {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+name, nil))
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: status=%d cache=%q", name, response.Code, response.Header().Get("Cache-Control"))
		}
	}
}

func TestHandlerRejectsTraversalAndEscapingSymlinks(t *testing.T) {
	root := t.TempDir()
	writeSiteFile(t, root, "index.html", "app")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets := []string{"/../secret.txt", "/%2e%2e/secret.txt", "/%5Csecret.txt"}
	if testsupport.TrySymlink(t, outside, filepath.Join(root, "escape.txt")) {
		targets = append(targets, "/escape.txt")
	}
	h := newTestHandler(t, root, true)
	for _, target := range targets {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusNotFound || response.Body.String() == "secret" {
			t.Fatalf("%s status=%d body=%q", target, response.Code, response.Body.String())
		}
	}
}

func TestHandlerDoesNotUseSPAFallbackForExistingDirectoryWithoutIndex(t *testing.T) {
	root := t.TempDir()
	writeSiteFile(t, root, "index.html", "app")
	if err := os.Mkdir(filepath.Join(root, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := newTestHandler(t, root, true)
	for _, target := range []string{"/assets", "/assets/"} {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusNotFound || response.Body.String() == "app" {
			t.Fatalf("%s status=%d body=%q", target, response.Code, response.Body.String())
		}
	}
}

func TestHandlerNeverServesOutsideFileWhileSymlinkIsReplaced(t *testing.T) {
	root := t.TempDir()
	writeSiteFile(t, root, "safe.txt", "safe")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "switch.txt")
	if !testsupport.TrySymlink(t, "safe.txt", link) {
		t.Skip("symlink creation requires privileges on Windows")
	}
	h := newTestHandler(t, root, false)

	done := make(chan struct{})
	var swaps sync.WaitGroup
	swaps.Add(1)
	go func() {
		defer swaps.Done()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			temporary := filepath.Join(root, fmt.Sprintf(".switch-%d", i%2))
			_ = os.Remove(temporary)
			target := "safe.txt"
			if i%2 == 1 {
				target = outside
			}
			if err := os.Symlink(target, temporary); err != nil {
				t.Errorf("create replacement symlink: %v", err)
				return
			}
			if err := os.Rename(temporary, link); err != nil {
				if windowsReplaceBlocked(err) {
					continue
				}
				t.Errorf("replace symlink: %v", err)
				return
			}
		}
	}()
	for range 2_000 {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/switch.txt", nil))
		if response.Body.String() == "secret" {
			close(done)
			swaps.Wait()
			t.Fatal("served file outside configured root")
		}
		if response.Code != http.StatusOK && response.Code != http.StatusNotFound {
			close(done)
			swaps.Wait()
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	}
	close(done)
	swaps.Wait()
}

// windowsReplaceBlocked reports whether Windows refused to rename over the
// link because a request still held it open, which it does without
// FILE_SHARE_DELETE while resolving the link. That swap is skipped; the
// handler maps the matching open error on its side to 404.
func windowsReplaceBlocked(err error) bool {
	const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
	return runtime.GOOS == "windows" && (errors.Is(err, fs.ErrPermission) || errors.Is(err, sharingViolation))
}

func TestHandlerRequiresAbsoluteExistingDirectory(t *testing.T) {
	if _, err := New("relative", false); err == nil {
		t.Fatal("relative directory accepted")
	}
	if _, err := New(filepath.Join(t.TempDir(), "missing"), false); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestHandlerCloseReleasesItsRoot(t *testing.T) {
	root := t.TempDir()
	h, err := New(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if h.root != nil {
		t.Fatal("root descriptor remained after close")
	}
	if err := h.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func writeSiteFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
