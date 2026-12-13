package pgbase

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

const maximumHostPolicyBytes = 1 << 20

type extensionHostPolicy struct {
	root                string
	nativePaths         bool
	origins             map[string]bool
	commands            map[string]string
	environment         map[string]string
	arguments           []string
	authMailCollections map[uuid.UUID]bool
	exit                func(int) error
	client              *http.Client
}

func newExtensionHostPolicy(options JavaScriptHostOptions) *extensionHostPolicy {
	c := &extensionHostPolicy{root: options.FilesystemRoot, origins: map[string]bool{}, commands: options.Commands, environment: options.Environment, arguments: options.Arguments, exit: options.ProcessExit, authMailCollections: map[uuid.UUID]bool{}}
	for _, id := range options.AuthMailCollections {
		c.authMailCollections[id] = true
	}
	for _, origin := range options.HTTPAllowedOrigins {
		c.origins[origin] = true
	}
	c.client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !c.allowedURL(request.URL) {
			return errors.New("redirect target is not allowed")
		}
		return nil
	}}
	return c
}

func (c *extensionHostPolicy) allowedURL(target *url.URL) bool {
	if target == nil || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		return false
	}
	return c.origins[target.Scheme+"://"+target.Host]
}

func (c *extensionHostPolicy) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if operation, native := strings.CutPrefix(method, "host."); native {
		// The same policy can serve native and legacy calls concurrently.
		scoped := *c
		scoped.nativePaths = true
		c = &scoped
		if strings.HasPrefix(operation, "os.") {
			method = operation
		}
	}
	switch method {
	case "host.filesystem.read", "host.filesystem.write":
		var request struct {
			Path       string      `json:"path"`
			DataBase64 string      `json:"dataBase64,omitempty"`
			Mode       os.FileMode `json:"mode,omitempty"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		if method == "host.filesystem.write" {
			data, err := base64.StdEncoding.DecodeString(request.DataBase64)
			if err != nil {
				return nil, errors.New("invalid base64 file data")
			}
			return c.writeFileBytes(request.Path, data, request.Mode)
		}
		data, err := c.readFile(request.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"dataBase64": base64.StdEncoding.EncodeToString(data), "size": len(data)})
	case "http.send":
		return c.send(ctx, raw)
	case "filesystem.fileFromURL":
		result, err := c.send(ctx, raw)
		if err != nil {
			return nil, err
		}
		var response struct {
			Body []byte `json:"body"`
		}
		if json.Unmarshal(result, &response) != nil {
			return nil, errors.New("invalid HTTP response")
		}
		return compatibilityInlineFile("", response.Body)
	case "filesystem.fileFromBytes":
		var request struct {
			Bytes any    `json:"bytes"`
			Name  string `json:"name"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		data, err := compatibilityBytes(request.Bytes)
		if err != nil {
			return nil, err
		}
		return compatibilityInlineFile(request.Name, data)
	case "filesystem.localPath", "os.rootPath":
		var request struct{ Root, Key string }
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		root, err := c.safePath(request.Root, false)
		if err != nil {
			return nil, err
		}
		scoped := *c
		scoped.root = root
		path, err := scoped.safePath(request.Key, true)
		if err != nil {
			return nil, err
		}
		relative, err := filepath.Rel(c.root, path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"path": relative})
	case "filesystem.local":
		var request struct {
			Root string `json:"root"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		path, err := c.safePath(request.Root, false)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"root": path})
	case "filesystem.localWrite":
		var request struct {
			Path, Data string
			Chunks     []string
			Content    any
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(request.Data)
		if request.Content != nil {
			data, err = compatibilityBytes(request.Content)
		}
		if err != nil {
			return nil, err
		}
		for _, chunk := range request.Chunks {
			decoded, err := base64.StdEncoding.DecodeString(chunk)
			if err != nil {
				return nil, err
			}
			if len(decoded) > maximumHostPolicyBytes-len(data) {
				return nil, errors.New("file exceeds host policy limit")
			}
			data = append(data, decoded...)
		}
		if len(data) > maximumHostPolicyBytes {
			return nil, errors.New("file exceeds host policy limit")
		}
		path, err := c.safePath(request.Path, true)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"written": true, "size": len(data)})
	case "filesystem.localCopy":
		var request struct{ Source, Destination string }
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		source, err := c.safePath(request.Source, false)
		if err != nil {
			return nil, err
		}
		destination, err := c.safePath(request.Destination, true)
		if err != nil {
			return nil, err
		}
		reader, err := os.Open(source)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(reader, maximumHostPolicyBytes+1))
		if err = errors.Join(err, reader.Close()); err != nil {
			return nil, err
		}
		if len(data) > maximumHostPolicyBytes {
			return nil, errors.New("file exceeds host policy limit")
		}
		if err := os.WriteFile(destination, data, 0600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"copied": true, "size": len(data)})
	case "filesystem.localReadRange":
		var request struct {
			Path         string
			Offset       int64
			MaximumBytes int
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		if request.Offset < 0 || request.MaximumBytes < 1 || request.MaximumBytes > maximumExtensionObjectChunk {
			return nil, errors.New("invalid local read range")
		}
		path, err := c.safePath(request.Path, false)
		if err != nil {
			return nil, err
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		if _, err := file.Seek(request.Offset, io.SeekStart); err != nil {
			return nil, err
		}
		data := make([]byte, request.MaximumBytes)
		n, readErr := file.Read(data)
		if readErr != nil && readErr != io.EOF {
			return nil, readErr
		}
		return json.Marshal(map[string]any{"data": base64.StdEncoding.EncodeToString(data[:n]), "eof": readErr == io.EOF || n < request.MaximumBytes})
	case "filesystem.fileFromPath":
		var request struct {
			Path string `json:"path"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		data, err := c.readFile(request.Path)
		if err != nil {
			return nil, err
		}
		return compatibilityInlineFile(filepath.Base(request.Path), data)
	case "os.getwd":
		if c.root == "" {
			return nil, errors.New("filesystem root is not configured")
		}
		return json.Marshal(c.root)
	case "os.args":
		if c.arguments == nil {
			return json.RawMessage("[]"), nil
		}
		return json.Marshal(c.arguments)
	case "os.tempDir":
		if c.root == "" {
			return nil, errors.New("filesystem root is not configured")
		}
		return json.Marshal(c.root)
	case "os.getenv":
		var request struct {
			Name string `json:"name"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		return json.Marshal(c.environment[request.Name])
	case "os.exit":
		var request struct {
			Code int `json:"code"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		if c.exit == nil {
			return nil, errors.New("process control is not configured")
		}
		if err := c.exit(request.Code); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"requested": true})
	case "os.stat":
		return c.stat(raw)
	case "os.readFile":
		var request struct {
			Path string `json:"path"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, err
		}
		data, err := c.readFile(request.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(base64.StdEncoding.EncodeToString(data))
	case "os.writeFile":
		return c.writeFile(raw)
	case "os.readDir":
		return c.readDir(raw)
	case "os.glob":
		return c.glob(raw)
	case "os.walk", "os.walkDir":
		return c.walk(raw)
	case "os.truncate", "os.mkdir", "os.mkdirAll", "os.rename", "os.remove", "os.removeAll":
		return c.mutatePath(method, raw)
	case "os.cmd":
		return c.command(ctx, raw)
	default:
		return nil, errors.New("unsupported JavaScript host operation")
	}
}

func (c *extensionHostPolicy) relativePath(name string) string {
	if !filepath.IsAbs(name) {
		return name
	}
	// Paths built from $os.getwd() or $os.tempDir() already include the
	// configured root. Other absolute names retain their root-relative meaning.
	if !c.nativePaths {
		if rel, err := filepath.Rel(c.root, name); err == nil && filepath.IsLocal(rel) {
			return rel
		}
	}
	name = filepath.Clean(name)
	return strings.TrimPrefix(name, filepath.VolumeName(name)+string(filepath.Separator))
}

func (c *extensionHostPolicy) safePath(name string, allowMissing bool) (string, error) {
	if c.root == "" {
		return "", errors.New("filesystem root is not configured")
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		return "", err
	}
	path := filepath.Join(c.root, c.relativePath(name))
	rel, err := filepath.Rel(c.root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes filesystem root")
	}
	check := path
	if allowMissing {
		for {
			_, err := os.Lstat(check)
			if err == nil {
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			parent := filepath.Dir(check)
			if parent == check {
				return "", err
			}
			check = parent
		}
	}
	real, err := filepath.EvalSymlinks(check)
	if err != nil {
		return "", err
	}
	rel, err = filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("symlink escapes filesystem root")
	}
	if check != path {
		// EvalSymlinks can leave a Windows junction as the last component.
		// The existing ancestor of a new file must resolve to a directory.
		info, err := os.Lstat(real)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("filesystem parent is not a directory")
		}
	}
	return path, nil
}
func (c *extensionHostPolicy) glob(raw json.RawMessage) (json.RawMessage, error) {
	var q struct {
		Path string `json:"path"`
	}
	if err := decodeExtensionInput(raw, &q); err != nil {
		return nil, err
	}
	// A wildcard is not a valid Windows filename. Check the literal prefix
	// before expansion, then resolve every match under the root below.
	pattern := filepath.Clean(c.relativePath(q.Path))
	prefix, suffix := pattern, ""
	if meta := strings.IndexAny(pattern, "*?["); meta >= 0 {
		prefix, _ = filepath.Split(pattern[:meta])
		suffix = pattern[len(prefix):]
	}
	base, err := c.safePath(prefix, true)
	if err != nil {
		return nil, err
	}
	// Only the script's pattern is a glob. The configured directory can
	// contain literal brackets and other metacharacters.
	relative, err := filepath.Rel(c.root, filepath.Join(base, suffix))
	if err != nil {
		return nil, err
	}
	values, err := fs.Glob(os.DirFS(c.root), filepath.ToSlash(relative))
	if err != nil {
		return nil, err
	}
	for _, value := range values {
		if _, err := c.safePath(filepath.FromSlash(value), false); err != nil {
			return nil, err
		}
	}
	if values == nil {
		values = []string{}
	}
	return json.Marshal(values)
}
func (c *extensionHostPolicy) walk(raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Path string `json:"path"`
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	root, err := c.safePath(request.Path, false)
	if err != nil {
		return nil, err
	}
	values := []string{}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		if rel != "." {
			values = append(values, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(values)
}

func (c *extensionHostPolicy) readFile(name string) ([]byte, error) {
	path, err := c.safePath(name, false)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maximumHostPolicyBytes+1))
	if len(data) > maximumHostPolicyBytes {
		return nil, errors.New("file exceeds host policy limit")
	}
	return data, err
}
func (c *extensionHostPolicy) stat(raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Path string `json:"path"`
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	path, err := c.safePath(request.Path, false)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"name": info.Name(), "size": info.Size(), "mode": uint32(info.Mode()), "modTime": info.ModTime(), "isDir": info.IsDir()})
}
func (c *extensionHostPolicy) writeFile(raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Path string      `json:"path"`
		Data any         `json:"data"`
		Mode os.FileMode `json:"mode"`
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	data, err := compatibilityBytes(request.Data)
	if err != nil {
		return nil, err
	}
	return c.writeFileBytes(request.Path, data, request.Mode)
}

func (c *extensionHostPolicy) writeFileBytes(name string, data []byte, mode os.FileMode) (json.RawMessage, error) {
	if len(data) > maximumHostPolicyBytes {
		return nil, errors.New("file exceeds host policy limit")
	}
	path, err := c.safePath(name, true)
	if err != nil {
		return nil, err
	}
	if mode == 0 {
		mode = 0600
	}
	if err := os.WriteFile(path, data, mode&0777); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"written": true})
}
func (c *extensionHostPolicy) readDir(raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Path string `json:"path"`
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	path, err := c.safePath(request.Path, false)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	if len(entries) > 1000 {
		return nil, errors.New("directory exceeds host policy limit")
	}
	result := make([]map[string]any, len(entries))
	for i, e := range entries {
		result[i] = map[string]any{"name": e.Name(), "isDir": e.IsDir(), "type": uint32(e.Type())}
	}
	return json.Marshal(result)
}
func (c *extensionHostPolicy) mutatePath(method string, raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Path, OldPath, NewPath string
		Size                   int64
		Mode                   os.FileMode
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	var err error
	switch method {
	case "os.truncate":
		var p string
		p, err = c.safePath(request.Path, false)
		if err == nil {
			err = os.Truncate(p, request.Size)
		}
	case "os.mkdir", "os.mkdirAll":
		var p string
		p, err = c.safePath(request.Path, true)
		if request.Mode == 0 {
			request.Mode = 0700
		}
		if err == nil && method == "os.mkdir" {
			err = os.Mkdir(p, request.Mode&0777)
		} else if err == nil {
			err = os.MkdirAll(p, request.Mode&0777)
		}
	case "os.rename":
		var a, b string
		a, err = c.safePath(request.OldPath, false)
		if err == nil {
			b, err = c.safePath(request.NewPath, true)
		}
		if err == nil {
			err = os.Rename(a, b)
		}
	case "os.remove", "os.removeAll":
		var p string
		p, err = c.safePath(request.Path, false)
		if err == nil && method == "os.remove" {
			err = os.Remove(p)
		} else if err == nil {
			err = os.RemoveAll(p)
		}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}
func (c *extensionHostPolicy) command(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Name  string   `json:"name"`
		Args  []string `json:"args"`
		Input string   `json:"input"`
		Env   []string `json:"env"`
		Dir   string   `json:"dir"`
		Mode  string   `json:"mode"`
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	binary := c.commands[request.Name]
	if binary == "" {
		return nil, errors.New("command is not allowed")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, request.Args...)
	cmd.Dir = c.root
	if request.Dir != "" {
		dir, pathErr := c.safePath(request.Dir, false)
		if pathErr != nil {
			return nil, pathErr
		}
		cmd.Dir = dir
	}
	cmd.Env = []string{}
	for k, v := range c.environment {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	for _, pair := range request.Env {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || c.environment[key] != value {
			return nil, errors.New("command environment is not allowed")
		}
	}
	cmd.Stdin = strings.NewReader(request.Input)
	var stdout, stderr, combined bytes.Buffer
	if request.Mode == "combined" {
		writer := &limitedWriter{writer: &combined, remaining: maximumHostPolicyBytes}
		cmd.Stdout = writer
		cmd.Stderr = writer
	} else {
		cmd.Stdout = &limitedWriter{writer: &stdout, remaining: maximumHostPolicyBytes}
		cmd.Stderr = &limitedWriter{writer: &stderr, remaining: maximumHostPolicyBytes}
	}
	err := cmd.Run()
	output := combined.Bytes()
	if request.Mode != "combined" {
		output = stdout.Bytes()
	}
	return json.Marshal(map[string]any{"output": base64.StdEncoding.EncodeToString(output), "stdout": base64.StdEncoding.EncodeToString(stdout.Bytes()), "stderr": base64.StdEncoding.EncodeToString(stderr.Bytes()), "success": err == nil, "error": errorString(err)})
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("process output exceeds compatibility limit")
	}
	n, err := w.writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}
func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
func compatibilityBytes(value any) ([]byte, error) {
	switch v := value.(type) {
	case string:
		if data, err := base64.StdEncoding.DecodeString(v); err == nil {
			return data, nil
		}
		return []byte(v), nil
	case []any:
		data := make([]byte, len(v))
		for i, n := range v {
			number, ok := n.(json.Number)
			if !ok {
				return nil, errors.New("invalid byte array")
			}
			integer, err := number.Int64()
			if err != nil || integer < 0 || integer > 255 {
				return nil, errors.New("invalid byte array")
			}
			data[i] = byte(integer)
		}
		return data, nil
	default:
		return nil, errors.New("invalid bytes")
	}
}

func (c *extensionHostPolicy) send(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var request struct {
		URL, Method, Body string
		Headers           map[string]string
		Timeout           int
	}
	if err := decodeExtensionInput(raw, &request); err != nil {
		return nil, err
	}
	target, err := url.Parse(request.URL)
	if err != nil || !c.allowedURL(target) {
		return nil, errors.New("HTTP origin is not allowed")
	}
	method := request.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, request.URL, strings.NewReader(request.Body))
	if err != nil {
		return nil, err
	}
	for k, v := range request.Headers {
		req.Header.Set(k, v)
	}
	response, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maximumHostPolicyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maximumHostPolicyBytes {
		return nil, errors.New("HTTP response exceeds compatibility limit")
	}
	headers := map[string][]string{}
	for k, v := range response.Header {
		headers[k] = append([]string(nil), v...)
	}
	bytes := make([]int, len(body))
	for index, value := range body {
		bytes[index] = int(value)
	}
	cookies := map[string]map[string]string{}
	for _, cookie := range response.Cookies() {
		cookies[cookie.Name] = map[string]string{"value": cookie.Value}
	}
	result := map[string]any{"statusCode": response.StatusCode, "headers": headers, "cookies": cookies, "body": bytes, "raw": string(body)}
	var decoded any
	if json.Unmarshal(body, &decoded) == nil {
		result["json"] = decoded
	}
	return json.Marshal(result)
}

// compatibilityInlineFile is the only inline descriptor accepted by the
// filesystem write bridge. It is intentionally small; larger data uses the
// opaque streaming writer handles.
func compatibilityInlineFile(name string, data []byte) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"kind": "inline", "name": name, "data": base64.StdEncoding.EncodeToString(data), "size": len(data)})
}
