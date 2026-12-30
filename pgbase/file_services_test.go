package pgbase

import (
	"slices"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

func TestFileCatalogUsesIndependentFieldPolicies(t *testing.T) {
	catalog := fileCatalog{allowedTypes: []string{"image/png", "application/pdf"}}
	field := schema.Field{Name: "scan", Type: schema.TypeFile}
	defaults := catalog.fieldPolicy(field)
	if defaults.MaximumBytes != 5<<20 || defaults.MaximumCount != 1 || defaults.Protected == nil || !*defaults.Protected || !slices.Equal(defaults.MimeTypes, catalog.allowedTypes) {
		t.Fatalf("unexpected default file policy: %+v", defaults)
	}
	defaults.MimeTypes[0] = "changed"
	if catalog.allowedTypes[0] != "image/png" {
		t.Fatal("file policy changed the server defaults")
	}

	size, count, protected := int64(1024), 2, false
	field.Required, field.Hidden = true, true
	field.Options = schema.FieldOptions{
		MaxFileSize: &size, MaxSelect: &count, Protected: &protected,
		MimeTypes: []string{"image/jpeg"}, Thumbs: []string{"32x32"},
	}
	custom := catalog.fieldPolicy(field)
	if custom.MaximumBytes != size || custom.MaximumCount != count || custom.Protected == nil || *custom.Protected ||
		!custom.Hidden || !custom.Required || !slices.Equal(custom.MimeTypes, field.Options.MimeTypes) || !slices.Equal(custom.Thumbs, field.Options.Thumbs) {
		t.Fatalf("unexpected field overrides: %+v", custom)
	}
	custom.MimeTypes[0], custom.Thumbs[0], *custom.Protected = "changed", "64x64", true
	if field.Options.MimeTypes[0] != "image/jpeg" || field.Options.Thumbs[0] != "32x32" || protected {
		t.Fatal("file policy changed the pinned schema")
	}
}
