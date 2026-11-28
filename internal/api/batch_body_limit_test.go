package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The configured maxBodyBytes (up to 148 MiB) exists so a multipart batch can
// carry files. A JSON batch has no file parts and is buffered and decoded
// whole, so it keeps the 48 MiB record-document cap, or a lower configured one.
func TestBatchRequestLimitKeepsJSONBodiesAtTheDocumentCap(t *testing.T) {
	for _, test := range []struct {
		name       string
		media      string
		configured bool
		maximum    int64
		want       int64
	}{
		{name: "JSON with default settings", media: "application/json", configured: true, maximum: maximumMultipartBatchRequestBytes, want: maximumBatchRequestBytes},
		{name: "JSON with a lower setting", media: "application/json", configured: true, maximum: 1 << 20, want: 1 << 20},
		{name: "JSON without settings", media: "application/json", want: maximumBatchRequestBytes},
		{name: "multipart with default settings", media: "multipart/form-data", configured: true, maximum: maximumMultipartBatchRequestBytes, want: maximumMultipartBatchRequestBytes},
		{name: "multipart with a lower setting", media: "multipart/form-data", configured: true, maximum: 1 << 20, want: 1 << 20},
		{name: "multipart without settings", media: "multipart/form-data", want: maximumMultipartBatchRequestBytes},
	} {
		if got := batchRequestLimit(test.media, test.maximum, test.configured); got != test.want {
			t.Fatalf("%s: limit = %d, want %d", test.name, got, test.want)
		}
	}
}

// The admin records import sends JSON batches, so it sizes its chunks by the
// JSON cap above. Its copy of that cap must not drift from the server's.
func TestAdminRecordImportUsesTheJSONBatchCap(t *testing.T) {
	const want = "export const jsonBatchBodyLimit = 48 * 1024 * 1024 + 4096;"
	if 48*1024*1024+4096 != maximumBatchRequestBytes {
		t.Fatalf("maximumBatchRequestBytes = %d; update %q in ui/admin/src/collections/recordImport.ts", maximumBatchRequestBytes, want)
	}
	source, err := os.ReadFile(filepath.Join("..", "..", "ui", "admin", "src", "collections", "recordImport.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "\n"+want+"\n") {
		t.Fatalf("ui/admin/src/collections/recordImport.ts must declare %q to match maximumBatchRequestBytes", want)
	}
}
