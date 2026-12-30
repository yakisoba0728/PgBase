// Package jsvm loads and executes trusted, local PgBase JavaScript extensions.
// It confines module loading to one immutable source snapshot; it is not an
// operating-system sandbox for hostile code.
package jsvm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
	"github.com/evanw/esbuild/pkg/api"
)

const (
	ManifestFormat       = "pgbase.scripts/v2"
	LegacyManifestFormat = "pgbase.scripts/v1"
	maximumManifestSize  = 1 << 20
	maximumModuleSize    = 1 << 20
	maximumBundleSize    = 8 << 20
	maximumSourceFiles   = 128
)

type HandlerRef struct {
	Module string `json:"module"`
	Export string `json:"export"`
}

type Route struct {
	Method               string     `json:"method"`
	Pattern              string     `json:"pattern"`
	Access               string     `json:"access"`
	Handler              HandlerRef `json:"handler"`
	Capabilities         []string   `json:"capabilities,omitempty"`
	MaximumRequestBytes  int64      `json:"maximumRequestBytes,omitempty"`
	MaximumResponseBytes int        `json:"maximumResponseBytes,omitempty"`
	// StreamResponse permits a route to use response adapters that send output
	// directly to the client. It cannot be combined with a response byte cap.
	StreamResponse bool `json:"streamResponse,omitempty"`
}

type Hook struct {
	Event        string      `json:"event"`
	Priority     int         `json:"priority,omitempty"`
	Before       *HandlerRef `json:"before,omitempty"`
	After        *HandlerRef `json:"after,omitempty"`
	Capabilities []string    `json:"capabilities,omitempty"`
}

type Job struct {
	Name         string     `json:"name"`
	Schedule     string     `json:"schedule"`
	Timezone     string     `json:"timezone,omitempty"`
	Handler      HandlerRef `json:"handler"`
	Capabilities []string   `json:"capabilities,omitempty"`
	// TimeoutMs optionally shortens the job's execution timeout. Without it
	// a job may run until the runtime's maximum timeout or its scheduler
	// deadline, whichever comes first.
	TimeoutMs int64 `json:"timeoutMs,omitempty"`
}

// MaximumJobTimeout is the largest TimeoutMs any runtime accepts. A runtime
// also rejects a value above its own maximum timeout.
const MaximumJobTimeout = 5 * time.Minute

type Migration struct {
	RuntimeFormat      string          `json:"runtimeFormat,omitempty"`
	ID                 string          `json:"id"`
	Module             string          `json:"module"`
	Up                 string          `json:"up"`
	Down               string          `json:"down,omitempty"`
	Dependencies       []string        `json:"dependencies,omitempty"`
	BeforeSnapshot     json.RawMessage `json:"beforeSnapshot,omitempty"`
	AfterSnapshot      json.RawMessage `json:"afterSnapshot,omitempty"`
	IrreversibleReason string          `json:"irreversibleReason,omitempty"`
}

type Manifest struct {
	Format     string      `json:"format"`
	Bootstrap  string      `json:"bootstrap,omitempty"`
	Routes     []Route     `json:"routes,omitempty"`
	Hooks      []Hook      `json:"hooks,omitempty"`
	Jobs       []Job       `json:"jobs,omitempty"`
	Migrations []Migration `json:"migrations,omitempty"`
}

type Bundle struct {
	root           string
	manifestSource []byte
	manifest       Manifest
	sources        map[string][]byte
	// Keep original TypeScript for watch snapshots. The runtime and migration
	// checksums continue to use the compiled CommonJS bytes in sources.
	typeScript map[string][]byte
	digest     string
}

type migrationSourceFile struct {
	Path   string `json:"path"`
	Length int    `json:"length"`
	SHA256 string `json:"sha256"`
	Source []byte `json:"source"`
}

type migrationSourceEnvelope struct {
	Format        string                `json:"format"`
	Migration     Migration             `json:"migration"`
	Sources       []migrationSourceFile `json:"sources"`
	RuntimeFormat string                `json:"runtimeFormat,omitempty"`
}

// MigrationBundle freezes one migration and only its declared module graph.
// The returned envelope is the checksum authority stored by UserMigration.
func (b *Bundle) MigrationBundle(id string) (*Bundle, []byte, error) {
	if b == nil {
		return nil, nil, errors.New("JavaScript bundle is nil")
	}
	var migration Migration
	found := false
	for _, candidate := range b.manifest.Migrations {
		if candidate.ID == id {
			migration, found = candidate, true
			break
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("JavaScript migration %q is not in the manifest", id)
	}
	names := append([]string{migration.Module}, migration.Dependencies...)
	for index, name := range names {
		canonical, err := b.canonicalModule(name)
		if err != nil {
			return nil, nil, fmt.Errorf("JavaScript migration %q source: %w", id, err)
		}
		names[index] = canonical
	}
	slices.Sort(names)
	names = slices.Compact(names)
	sources := make(map[string][]byte, len(names))
	originals := make(map[string][]byte)
	files := make([]migrationSourceFile, 0, len(names))
	for _, name := range names {
		source := append([]byte(nil), b.sources[name]...)
		digest := sha256.Sum256(source)
		sources[name] = source
		if original, ok := b.typeScript[name]; ok {
			originals[name] = original
		}
		files = append(files, migrationSourceFile{Path: name, Length: len(source), SHA256: hex.EncodeToString(digest[:]), Source: source})
	}
	runtimeFormat := migration.RuntimeFormat
	if runtimeFormat == "" {
		runtimeFormat = b.manifest.Format
	}
	// Runtime selection is metadata, not part of historical v1 source bytes.
	migration.RuntimeFormat = ""
	envelopeSource := migrationSourceEnvelope{Format: "pgbase.js-migration-source/v1", Migration: migration, Sources: files}
	if runtimeFormat == ManifestFormat {
		envelopeSource.Format = "pgbase.js-migration-source/v2"
		envelopeSource.RuntimeFormat = ManifestFormat
	}
	envelope, err := json.Marshal(envelopeSource)
	if err != nil {
		return nil, nil, err
	}
	manifest := Manifest{Format: runtimeFormat, Migrations: []Migration{migration}}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, nil, err
	}
	result := &Bundle{root: b.root, manifestSource: manifestBytes, manifest: manifest, sources: sources, typeScript: originals}
	if err := result.validateReferences(); err != nil {
		return nil, nil, err
	}
	result.digest = bundleDigest(manifestBytes, sources)
	return result, envelope, nil
}

func LoadBundle(directory string) (*Bundle, error) {
	if directory == "" || !filepath.IsAbs(directory) || strings.IndexByte(directory, 0) >= 0 {
		return nil, errors.New("JavaScript directory must be an absolute path")
	}
	root := filepath.Clean(directory)
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("inspect JavaScript directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("JavaScript directory must be a real directory, not a symlink")
	}
	manifestBytes, err := readRegularFile(filepath.Join(root, "pgbase.scripts.json"), maximumManifestSize)
	if err != nil {
		return nil, fmt.Errorf("read JavaScript manifest: %w", err)
	}
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(manifestBytes, []byte("\xef\xbb\xbf"))))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode JavaScript manifest: %w", err)
	}
	if err := ensureJSONEnd(decoder); err != nil {
		return nil, fmt.Errorf("decode JavaScript manifest: %w", err)
	}
	if manifest.Format != ManifestFormat && manifest.Format != LegacyManifestFormat {
		return nil, fmt.Errorf("JavaScript manifest format must be %q or %q", ManifestFormat, LegacyManifestFormat)
	}

	sources := make(map[string][]byte)
	originals := make(map[string][]byte)
	inputSize, total := 0, 0
	err = filepath.WalkDir(root, func(filename string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if filename == root {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("JavaScript source cannot be a symlink: %s", filepath.Base(filename))
		}
		if entry.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("JavaScript source must be a regular file: %s", filepath.Base(filename))
		}
		relative, err := filepath.Rel(root, filename)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if name == "pgbase.scripts.json" || (!strings.HasSuffix(name, ".js") && !strings.HasSuffix(name, ".ts") && !strings.HasSuffix(name, ".json")) {
			return nil
		}
		if len(sources) >= maximumSourceFiles {
			return fmt.Errorf("JavaScript bundle contains more than %d source files", maximumSourceFiles)
		}
		contents, err := readRegularFile(filename, maximumModuleSize)
		if err != nil {
			return fmt.Errorf("read JavaScript source %s: %w", name, err)
		}
		inputSize += len(contents)
		if inputSize > maximumBundleSize {
			return fmt.Errorf("JavaScript bundle exceeds %d bytes", maximumBundleSize)
		}
		if strings.HasSuffix(name, ".ts") {
			originals[name] = contents
			transformed := api.Transform(string(contents), api.TransformOptions{Loader: api.LoaderTS, Format: api.FormatCommonJS, Target: api.ES2020, Sourcefile: name, Sourcemap: api.SourceMapNone})
			if len(transformed.Errors) > 0 {
				return fmt.Errorf("transpile TypeScript source %s: %s", name, transformed.Errors[0].Text)
			}
			contents = transformed.Code
		}
		total += len(contents)
		if total > maximumBundleSize {
			return fmt.Errorf("JavaScript bundle exceeds %d bytes", maximumBundleSize)
		}
		sources[name] = contents
		return nil
	})
	if err != nil {
		return nil, err
	}
	bundle := &Bundle{root: root, manifestSource: append([]byte(nil), manifestBytes...), manifest: manifest, sources: sources, typeScript: originals}
	if err := bundle.validateReferences(); err != nil {
		return nil, err
	}
	bundle.digest = bundleDigest(manifestBytes, sources)
	return bundle, nil
}

func ensureJSONEnd(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

func readRegularFile(filename string, maximum int64) (contents []byte, err error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, errors.New("file is not regular or exceeds its size limit")
	}
	contents, err = io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(contents)) > maximum {
		return nil, errors.New("file exceeds its size limit")
	}
	return contents, nil
}

type manifestHandler struct {
	ref    HandlerRef
	format string
}

// Bundle validation and runtime compilation must see the same ordered set
// of exports, including the runtime format frozen with each migration.
func (m Manifest) handlers() []manifestHandler {
	handlers := make([]manifestHandler, 0, len(m.Routes)+len(m.Hooks)*2+len(m.Jobs)+len(m.Migrations)*2)
	for _, route := range m.Routes {
		handlers = append(handlers, manifestHandler{route.Handler, m.Format})
	}
	for _, hook := range m.Hooks {
		for _, ref := range []*HandlerRef{hook.Before, hook.After} {
			if ref != nil {
				handlers = append(handlers, manifestHandler{*ref, m.Format})
			}
		}
	}
	for _, job := range m.Jobs {
		handlers = append(handlers, manifestHandler{job.Handler, m.Format})
	}
	for _, migration := range m.Migrations {
		format := migration.RuntimeFormat
		if format == "" {
			format = m.Format
		}
		up := HandlerRef{Module: migration.Module, Export: migration.Up}
		handlers = append(handlers, manifestHandler{up, format})
		if migration.Down != "" {
			down := HandlerRef{Module: migration.Module, Export: migration.Down}
			handlers = append(handlers, manifestHandler{down, format})
		}
	}
	return handlers
}

func (b *Bundle) validateReferences() error {
	if b.manifest.Bootstrap != "" {
		if _, err := b.canonicalModule(b.manifest.Bootstrap); err != nil {
			return fmt.Errorf("JavaScript bootstrap module: %w", err)
		}
	}
	for _, hook := range b.manifest.Hooks {
		if hook.Before == nil && hook.After == nil {
			return fmt.Errorf("JavaScript hook %q has no before or after handler", hook.Event)
		}
	}
	for _, job := range b.manifest.Jobs {
		if job.TimeoutMs < 0 || job.TimeoutMs > MaximumJobTimeout.Milliseconds() {
			return fmt.Errorf("JavaScript job %q timeoutMs must be between 1 and %d", job.Name, MaximumJobTimeout.Milliseconds())
		}
	}
	for _, migration := range b.manifest.Migrations {
		if migration.RuntimeFormat != "" && migration.RuntimeFormat != ManifestFormat && migration.RuntimeFormat != LegacyManifestFormat {
			return fmt.Errorf("JavaScript migration %q runtimeFormat must be %q or %q", migration.ID, ManifestFormat, LegacyManifestFormat)
		}
		if migration.Down == "" && migration.IrreversibleReason == "" {
			return fmt.Errorf("JavaScript migration %q needs down or irreversibleReason", migration.ID)
		}
		for _, dependency := range migration.Dependencies {
			if _, err := b.canonicalModule(dependency); err != nil {
				return fmt.Errorf("JavaScript migration %q dependency: %w", migration.ID, err)
			}
		}
		if err := b.validateMigrationDependencyClosure(migration); err != nil {
			return err
		}
	}
	for _, handler := range b.manifest.handlers() {
		ref := handler.ref
		if ref.Export == "" || len(ref.Export) > 128 || strings.ContainsAny(ref.Export, "\x00\r\n") {
			return errors.New("JavaScript handler export is invalid")
		}
		if _, err := b.canonicalModule(ref.Module); err != nil {
			return fmt.Errorf("JavaScript handler module %q: %w", ref.Module, err)
		}
	}
	return nil
}

func (b *Bundle) validateMigrationDependencyClosure(migration Migration) error {
	allowed := make(map[string]bool, len(migration.Dependencies)+1)
	for _, name := range append([]string{migration.Module}, migration.Dependencies...) {
		canonical, err := b.canonicalModule(name)
		if err != nil {
			return fmt.Errorf("JavaScript migration %q source %q: %w", migration.ID, name, err)
		}
		allowed[canonical] = true
	}
	for module := range allowed {
		if strings.HasSuffix(module, ".json") {
			continue
		}
		required, err := staticCommonJSRequires(module, b.sources[module])
		if err != nil {
			return fmt.Errorf("JavaScript migration %q source %q: %w", migration.ID, module, err)
		}
		for _, requested := range required {
			if requested == "pgbase" {
				continue
			}
			if !strings.HasPrefix(requested, "./") && !strings.HasPrefix(requested, "../") {
				return fmt.Errorf("JavaScript migration %q source %q requires unsupported module %q", migration.ID, module, requested)
			}
			resolved, err := b.importModule(path.Clean(path.Join(path.Dir(module), requested)))
			if err != nil {
				return fmt.Errorf("JavaScript migration %q source %q requires %q: %w", migration.ID, module, requested, err)
			}
			if !allowed[resolved] {
				return fmt.Errorf("JavaScript migration %q source %q requires undeclared dependency %q", migration.ID, module, resolved)
			}
		}
	}
	return nil
}

func staticCommonJSRequires(filename string, source []byte) ([]string, error) {
	program, err := parser.ParseFile(nil, filename, source, 0)
	if err != nil {
		return nil, err
	}
	required := []string{}
	requireIdentifiers, directRequireCalls := 0, 0
	var visit func(reflect.Value) error
	visit = func(value reflect.Value) error {
		if !value.IsValid() {
			return nil
		}
		if value.Kind() == reflect.Interface {
			if value.IsNil() {
				return nil
			}
			return visit(value.Elem())
		}
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return nil
			}
			if value.CanInterface() {
				if _, ok := value.Interface().(ast.Node); !ok {
					return nil
				}
				if identifier, ok := value.Interface().(*ast.Identifier); ok && identifier.Name.String() == "require" {
					requireIdentifiers++
				}
				if call, ok := value.Interface().(*ast.CallExpression); ok {
					if identifier, ok := call.Callee.(*ast.Identifier); ok && identifier.Name.String() == "require" {
						directRequireCalls++
						if len(call.ArgumentList) != 1 {
							return errors.New("migration require must have one static string argument")
						}
						literal, ok := call.ArgumentList[0].(*ast.StringLiteral)
						if !ok {
							return errors.New("dynamic require is not supported in migration source")
						}
						required = append(required, literal.Value.String())
					}
				}
			}
			return visit(value.Elem())
		}
		switch value.Kind() {
		case reflect.Struct:
			for index := 0; index < value.NumField(); index++ {
				if err := visit(value.Field(index)); err != nil {
					return err
				}
			}
		case reflect.Slice, reflect.Array:
			for index := 0; index < value.Len(); index++ {
				if err := visit(value.Index(index)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, statement := range program.Body {
		if err := visit(reflect.ValueOf(statement)); err != nil {
			return nil, err
		}
	}
	for _, declaration := range program.DeclarationList {
		if err := visit(reflect.ValueOf(declaration)); err != nil {
			return nil, err
		}
	}
	if requireIdentifiers != directRequireCalls {
		return nil, errors.New("migration require cannot be aliased, passed, or accessed as a property")
	}
	return required, nil
}

func (b *Bundle) canonicalModule(name string) (string, error) {
	// Manifest declarations also select the source files in the migration
	// checksum. Preserve their historical preference for TypeScript over JSON.
	if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".json") {
		return b.resolveModule(name)
	}
	return b.resolveModule(name, ".js", ".ts", ".json")
}

func (b *Bundle) importModule(name string) (string, error) {
	// CommonJS has always tried .js and .json after the exact name, even
	// for spellings such as "./settings.ts" that can mean settings.ts.js.
	return b.resolveModule(name, ".js", ".json", ".ts")
}

func (b *Bundle) resolveModule(name string, suffixes ...string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.IndexByte(name, 0) >= 0 || path.IsAbs(name) || path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return "", errors.New("module path must be a canonical relative path")
	}
	if _, ok := b.sources[name]; ok {
		return name, nil
	}
	for _, suffix := range suffixes {
		if _, ok := b.sources[name+suffix]; ok {
			return name + suffix, nil
		}
	}
	return "", errors.New("module is not in the immutable source snapshot")
}

func bundleDigest(manifest []byte, sources map[string][]byte) string {
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	slices.Sort(names)
	hash := sha256.New()
	hash.Write([]byte("pgbase-js-bundle-v1\x00"))
	hash.Write(manifest)
	for _, name := range names {
		hashData := fmt.Sprintf("\x00%d:%s\x00%d:", len(name), name, len(sources[name]))
		hash.Write([]byte(hashData))
		hash.Write(sources[name])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (b *Bundle) Manifest() Manifest {
	manifest := b.manifest
	manifest.Routes = append([]Route(nil), manifest.Routes...)
	manifest.Hooks = append([]Hook(nil), manifest.Hooks...)
	manifest.Jobs = append([]Job(nil), manifest.Jobs...)
	manifest.Migrations = append([]Migration(nil), manifest.Migrations...)
	return manifest
}

func (b *Bundle) Digest() string {
	if b == nil {
		return ""
	}
	return b.digest
}

// SnapshotDigest tracks source-only edits without changing the runtime
// digest or the checksummed migration envelope.
func (b *Bundle) SnapshotDigest() string {
	if b == nil || len(b.typeScript) == 0 {
		return b.Digest()
	}
	return bundleDigest(b.manifestSource, b.snapshotSources())
}

func (b *Bundle) snapshotSources() map[string][]byte {
	files := make(map[string][]byte, len(b.sources)+1)
	for name, source := range b.sources {
		if original, ok := b.typeScript[name]; ok {
			source = original
		}
		files[name] = source
	}
	return files
}

func (b *Bundle) Source(name string) []byte {
	if b == nil {
		return nil
	}
	canonical, err := b.canonicalModule(name)
	if err != nil {
		return nil
	}
	return append([]byte(nil), b.sources[canonical]...)
}

// WriteSnapshot creates a private immutable input directory for a development
// supervisor. The caller owns removal of the returned directory.
func (b *Bundle) WriteSnapshot(parent string) (string, error) {
	if b == nil || len(b.manifestSource) == 0 {
		return "", errors.New("JavaScript bundle is nil")
	}
	directory, err := os.MkdirTemp(parent, "pgbase-js-snapshot-")
	if err != nil {
		return "", err
	}
	failed := true
	defer func() {
		if failed {
			_ = os.RemoveAll(directory)
		}
	}()
	if err := os.Chmod(directory, 0o700); err != nil {
		return "", err
	}
	files := b.snapshotSources()
	files["pgbase.scripts.json"] = b.manifestSource
	for name, source := range files {
		filename := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filename, source, 0o600); err != nil {
			return "", err
		}
	}
	failed = false
	return directory, nil
}
