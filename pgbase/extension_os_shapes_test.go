package pgbase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/jsvm"
)

func TestPocketBaseOSShapesUseRootedRealHostEffects(t *testing.T) {
	root, bundleDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "input.bin"), []byte{0, 1, 127, 128, 255}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		extensionDirectoryLink(t, root, "link", "folder")
	} else if err := os.Symlink("input.bin", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	manifest := `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/os","access":"public","handler":{"module":"route.js","export":"run"},"capabilities":["os"]}]}`
	source := `exports.run=()=>{const info=$os.stat("input.bin"),entries=$os.readDir("."),cmd=$os.cmd("echo","-test.run=^TestExtensionEcho$","deferred"),before=$os.readFile("input.bin"),output=cmd.output(),root=$os.openRoot(".");const nested=root.fs().readFile("input.bin");root.close();let closed=false;try{root.fs().stat("input.bin")}catch(e){closed=true}return {regular:entries.find(e=>e.name()==="input.bin").isFile(),directory:entries.find(e=>e.name()==="folder").isFile(),symlink:entries.find(e=>e.name()==="link").isFile(),name:info.name(),size:info.size(),dir:info.isDir(),entry:entries[0].name(),bytes:Array.from(before),nested:Array.from(nested),command:Array.from(output),isCommand:cmd instanceof Command,temp:$os.tempDir(),closed}}`
	for name, data := range map[string]string{"pgbase.scripts.json": manifest, "route.js": source} {
		if err := os.WriteFile(filepath.Join(bundleDir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := jsvm.LoadBundle(bundleDir)
	if err != nil {
		t.Fatalf("%v unwrap=%v", err, errors.Unwrap(err))
	}
	engine, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatalf("%v unwrap=%v", err, errors.Unwrap(err))
	}
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	options, err := (PocketBaseCompatibilityOptions{FilesystemRoot: root, Commands: map[string]string{"echo": extensionTestExecutable(t)}}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	host := &extensionHost{bridge: &extensionBridge{hostPolicy: newExtensionHostPolicy(options)}, valid: true}
	out, err := engine.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"os"}, Host: host})
	if err != nil {
		t.Fatalf("%v unwrap=%v", err, errors.Unwrap(err))
	}
	text := string(out)
	for _, want := range []string{`"regular":true`, `"directory":false`, `"symlink":false`, `"bytes":[0,1,127,128,255]`, `"nested":[0,1,127,128,255]`, `"size":5`, `"isCommand":true`, `"closed":true`, `100,101,102,101,114,114,101,100,10`} {
		if !strings.Contains(text, want) {
			t.Fatalf("output=%s missing=%s", text, want)
		}
	}
}

func TestPocketBaseFilesystemRoundTripsHostPathsAndDirectoryEntries(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project [dev]")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	options, err := (JavaScriptHostOptions{FilesystemRoot: root}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	writeJavaScriptFixture(t, directory, `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/paths","access":"public","handler":{"module":"route.js","export":"run"},"capabilities":["os","filesystem"]}]}`, `
exports.run = () => {
  $os.mkdir("data");
  $os.mkdirAll("data/sub/assets");
  const path = $filepath.join($os.tempDir(), "data", "sub", "assets", "sample.txt");
  $os.writeFile(path, [0, 127, 255]);
  const assets = $filepath.join($os.getwd(), "data", "sub", "assets");
  const dir = $os.dirFS(assets);
  const entry = dir.readDir()[0];
  const data = dir.readFile(entry.name());
  return [
    entry.isFile(), entry.info().name(), data instanceof Uint8Array, Array.from(data),
    $filepath.glob($filepath.join(assets, "*.txt")), $filepath.glob("data/*/assets/*.txt"),
    $filepath.walk(assets), $filepath.walkDir(assets), dir.walkDir(), $os.args.length
  ];
};`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	host := &extensionHost{bridge: &extensionBridge{hostPolicy: newExtensionHostPolicy(options)}, valid: true}
	out, err := engine.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"os", "filesystem"}, Host: host})
	if err != nil {
		t.Fatalf("%v unwrap=%v", err, errors.Unwrap(err))
	}
	if want := `[true,"sample.txt",true,[0,127,255],["data/sub/assets/sample.txt"],["data/sub/assets/sample.txt"],["sample.txt"],["sample.txt"],["sample.txt"],0]`; string(out) != want {
		t.Fatalf("output=%s want=%s", out, want)
	}
}

func TestNativeRootRelativePaths(t *testing.T) {
	options, err := (JavaScriptHostOptions{FilesystemRoot: t.TempDir()}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	// Native absolute names start at the configured root, even if their
	// components happen to match the root's own host path. Only the legacy
	// API round-trips the physical directory returned by $os.getwd().
	root := options.FilesystemRoot
	relative, err := filepath.Rel(filepath.VolumeName(root)+string(filepath.Separator), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, relative), 0700); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	writeJavaScriptFixture(t, directory, `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/native-path","access":"public","handler":{"module":"route.js","export":"run"},"capabilities":["os","filesystem"]}]}`, `
exports.run = () => {
  const fs = require("pgbase").filesystem;
  const path = $filepath.join($os.getwd(), "file");
  $os.writeFile(path, [65]);
  fs.write({path, dataBase64:"QkM="});
  return [Array.from($os.readFile(path)), fs.read({path}).dataBase64, fs.stat({path}).size];
};`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	host := &extensionHost{bridge: &extensionBridge{hostPolicy: newExtensionHostPolicy(options)}, valid: true}
	out, err := engine.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"os", "filesystem"}, Host: host})
	if err != nil || string(out) != `[[65],"QkM=",2]` {
		t.Fatalf("output=%s err=%v", out, err)
	}
}

func TestPocketBaseOSRejectsUnlistedCommandAndCancelledInvocation(t *testing.T) {
	options, err := (PocketBaseCompatibilityOptions{FilesystemRoot: t.TempDir(), Commands: map[string]string{"echo": extensionTestExecutable(t)}}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	adapter := newExtensionHostPolicy(options)
	if _, err := adapter.call(t.Context(), "os.cmd", []byte(`{"name":"sh","args":["-c","exit 0"]}`)); err == nil {
		t.Fatal("unlisted command executed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw, err := adapter.call(ctx, "os.cmd", []byte(`{"name":"echo","args":["-test.run=^TestExtensionEcho$","cancelled"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"success":true`) {
		t.Fatal("cancelled command executed")
	}
}
