//go:build integration

package pgbase

import (
	"net/http"
	"strings"
	"testing"
)

// The admin type download runs through the full server stack: admission,
// the buffered response policy and the schema export it renders from.
func TestSchemaTypesHTTPDownload(t *testing.T) {
	app := newPublicUsersApp(t, true)
	cookie, csrf := setupPublicUsersAdministrator(t, app)
	createPublicUsersCollection(t, app, cookie, csrf, "typed_notes")

	assertPublicUsersStatus(t, publicUsersRequest(t, app, http.MethodGet, "/api/admin/schema/types?lang=ts", nil, "", nil, nil), http.StatusUnauthorized)

	typescript := publicUsersRequest(t, app, http.MethodGet, "/api/admin/schema/types?lang=ts", nil, "", cookie, nil)
	assertPublicUsersStatus(t, typescript, http.StatusOK)
	if disposition := typescript.Header().Get("Content-Disposition"); disposition != `attachment; filename="pgbase-types.ts"` {
		t.Fatalf("Content-Disposition=%q", disposition)
	}
	body := typescript.Body.String()
	for _, fragment := range []string{"export type TypedNotesRecord = {", "  title: string;\n", "  typed_notes: { record: TypedNotesRecord; create: TypedNotesCreate };\n"} {
		if !strings.Contains(body, fragment) {
			t.Fatalf("TypeScript download lacks %q:\n%s", fragment, body)
		}
	}

	dart := publicUsersRequest(t, app, http.MethodGet, "/api/admin/schema/types?lang=dart", nil, "", cookie, nil)
	assertPublicUsersStatus(t, dart, http.StatusOK)
	if !strings.Contains(dart.Body.String(), "final class TypedNotesRecord {") || dart.Header().Get("Content-Disposition") != `attachment; filename="pgbase_types.dart"` {
		t.Fatalf("Dart download headers=%v body=%s", dart.Header(), dart.Body.String())
	}
	assertPublicUsersStatus(t, publicUsersRequest(t, app, http.MethodGet, "/api/admin/schema/types?lang=go", nil, "", cookie, nil), http.StatusBadRequest)
}
