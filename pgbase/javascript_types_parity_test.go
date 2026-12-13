package pgbase

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/jsvm"
)

func TestJavaScriptTypeDeclarationsCoverInstalledAppInventory(t *testing.T) {
	directory := t.TempDir()
	writeJavaScriptFixture(t, directory, `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/inventory","access":"public","handler":{"module":"route.js","export":"run"}}]}`, `
exports.run = () => {
  const root = $os.openRoot(".");
  return {
    "interface App": Object.keys($app),
    "const $os:": Object.keys($os),
    "const $filepath:": Object.keys($filepath),
    "interface OSDirectory": Object.keys($os.dirFS(".")),
    "interface OSRoot": Object.keys(root),
    "interface OSRootFS": Object.keys(root.fs())
  };
};`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	raw, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler})
	if err != nil {
		t.Fatal(err)
	}
	var inventories map[string][]string
	if err := json.Unmarshal(raw, &inventories); err != nil {
		t.Fatal(err)
	}
	declarations := LegacyJavaScriptTypeDeclarations()
	for scope, names := range inventories {
		lines := regexp.MustCompile(`(?m)^    ` + regexp.QuoteMeta(scope) + ` \{.*$`)
		declared := strings.Join(lines.FindAllString(declarations, -1), "\n")
		for _, name := range names {
			// Enumerate the args getter without invoking a host operation.
			suffix := `(?:<[^>]+>)?\s*\(`
			if name == "args" || name == "root" {
				suffix = `\s*:`
			}
			member := regexp.MustCompile(`(?:^|[; ]+)` + regexp.QuoteMeta(name) + suffix)
			if !member.MatchString(declared) {
				t.Errorf("installed member %s is missing from %s", name, scope)
			}
		}
	}
}

func TestJavaScriptTypeDeclarationArtifactIsCurrent(t *testing.T) {
	for name, declarations := range map[string]string{
		"pgbase.d.ts":        JavaScriptTypeDeclarations(),
		"pgbase-legacy.d.ts": LegacyJavaScriptTypeDeclarations(),
	} {
		artifact, err := os.ReadFile("../sdk/javascript/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if string(artifact) != declarations {
			t.Fatalf("sdk/javascript/%s is not synchronized with type declarations", name)
		}
	}
}
