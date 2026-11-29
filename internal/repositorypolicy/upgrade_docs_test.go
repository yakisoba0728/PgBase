package repositorypolicy

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/migrations/system"
)

// The upgrade guide states one current schema requirement; a new system
// migration must move it, or operators compare `migrate status` against a
// stale version and keep an incompatible rollback artifact.
func TestUpgradeGuideStatesTheLatestSchemaRequirement(t *testing.T) {
	var latest int64
	for _, migration := range system.Migrations() {
		latest = max(latest, migration.Version)
	}
	if latest == 0 {
		t.Fatal("no embedded system migrations")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "upgrades.md"))
	if err != nil {
		t.Fatal(err)
	}
	guide := string(raw)
	requirements := regexp.MustCompile(`requires schema (\d+)`).FindAllStringSubmatch(guide, -1)
	if len(requirements) != 1 || requirements[0][1] != fmt.Sprint(latest) {
		t.Fatalf("docs/upgrades.md must say \"requires schema %d\" exactly once; found %q", latest, requirements)
	}
	start := strings.Index(guide, "**Current requirement:**")
	if start < 0 {
		t.Fatal("docs/upgrades.md has no **Current requirement:** paragraph")
	}
	paragraph, _, _ := strings.Cut(guide[start:], "\n\n")
	for _, want := range []string{
		fmt.Sprintf("requires schema %d", latest),
		fmt.Sprintf("`current=%d latest=%d dirty=false`", latest, latest),
		fmt.Sprintf("compatible with schema %d", latest),
	} {
		if !strings.Contains(paragraph, want) {
			t.Errorf("current requirement paragraph lacks %q:\n%s", want, paragraph)
		}
	}
}
