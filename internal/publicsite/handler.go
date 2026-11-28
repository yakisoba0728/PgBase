// Package publicsite serves an optional user-owned static site from disk.
package publicsite

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// documentExtensions name files that keep their URL across deployments even
// when a bundler emits them, such as pages and manifests, so they are never
// cached as immutable whatever their name looks like.
var documentExtensions = map[string]bool{
	".html": true, ".htm": true, ".json": true, ".xml": true, ".txt": true, ".webmanifest": true,
}

// immutableAsset reports whether name carries a bundler content hash
// (app-01234567.js, index-BxQ3k9aZ.css, app.a1b2c3d4.js) and may therefore be
// cached for a year. Bundlers append the hash as the last '-' or '.' segment
// of the stem, so only that segment is examined. Hyphenated words such as
// terms-of-service.html or apple-touch-icon.png are not hashes: the segment
// must be at least eight characters and contain a digit or a
// lowercase-to-uppercase transition that ordinary words do not have. Names
// such as hero-image-v2.webp, team-photo-2024.jpg or
// android-chrome-192x192.png therefore revalidate. A hash that itself contains
// '-' is not recognized and falls back to revalidation, which is safe.
func immutableAsset(name string) bool {
	base := path.Base(name)
	extension := path.Ext(base)
	if len(extension) < 2 || documentExtensions[strings.ToLower(extension)] || !alphanumeric(extension[1:]) {
		return false
	}
	stem := strings.TrimSuffix(base, extension)
	separator := strings.LastIndexAny(stem, "-.")
	if separator <= 0 {
		return false
	}
	return contentHash(stem[separator+1:])
}

func contentHash(run string) bool {
	if len(run) < 8 {
		return false
	}
	hashLike := false
	for index := 0; index < len(run); index++ {
		character := run[index]
		switch {
		case character >= '0' && character <= '9':
			hashLike = true
		case character >= 'A' && character <= 'Z':
			if index > 0 && (run[index-1] >= 'a' && run[index-1] <= 'z' || run[index-1] >= '0' && run[index-1] <= '9') {
				hashLike = true
			}
		case character >= 'a' && character <= 'z', character == '_':
		default:
			return false
		}
	}
	return hashLike
}

func alphanumeric(value string) bool {
	for index := 0; index < len(value); index++ {
		character := value[index]
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9') {
			return false
		}
	}
	return true
}

const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

type Handler struct {
	root *os.Root
	spa  bool
}

// New constructs a handler rooted at an existing directory. The resolved root
// is retained so every individual opened path can be checked against it after
// symlink resolution.
func New(root string, spa bool) (*Handler, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("public directory must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errors.New("resolve public directory")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return nil, errors.New("public directory must exist and be a directory")
	}
	rootHandle, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, errors.New("open public directory")
	}
	return &Handler{root: rootHandle, spa: spa}, nil
}

// Close releases the descriptor retained for the public-site root. It is
// called after HTTP shutdown, when no request can still use the handler.
func (h *Handler) Close() error {
	if h == nil || h.root == nil {
		return nil
	}
	err := h.root.Close()
	h.root = nil
	return err
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if unsafePath(r.URL.Path, r.URL.RawPath) {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" || strings.HasSuffix(r.URL.Path, "/") {
		if h.serveNamed(w, r, path.Join(name, "index.html")) {
			return
		}
		http.NotFound(w, r)
		return
	}
	if h.serveNamed(w, r, name) {
		return
	}
	// A directory has only one public representation: its own index.html.
	// Do not turn an extensionless existing directory into an SPA deep link.
	if info, err := h.root.Stat(name); err == nil && info.IsDir() {
		http.NotFound(w, r)
		return
	}
	if h.spa && path.Ext(name) == "" && h.serveNamed(w, r, "index.html") {
		return
	}
	http.NotFound(w, r)
}

func (h *Handler) serveNamed(w http.ResponseWriter, r *http.Request, name string) bool {
	file, info, err := h.open(name)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	if contentType := mime.TypeByExtension(path.Ext(name)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	// PublicDir is an executable frontend surface. Override the API-safe
	// default only for a file that was opened beneath the configured root.
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
	if immutableAsset(name) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, info.ModTime(), file)
	return true
}

func (h *Handler) open(name string) (*os.File, os.FileInfo, error) {
	if name == "." || name == "" || strings.HasPrefix(name, "/") || unsafePath("/"+name, "") {
		return nil, nil, os.ErrNotExist
	}
	// os.Root keeps a descriptor for the configured root and resolves each
	// component beneath it. Its Open operation follows only in-root relative
	// symlinks, so replacement between validation and opening cannot escape.
	file, err := h.root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, os.ErrNotExist
	}
	return file, info, nil
}

func unsafePath(decoded, raw string) bool {
	if strings.Contains(decoded, "\\") || strings.Contains(decoded, "//") || strings.ContainsRune(decoded, 0) || strings.Contains(strings.ToLower(raw), "%5c") {
		return true
	}
	for _, segment := range strings.Split(strings.TrimPrefix(decoded, "/"), "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}
