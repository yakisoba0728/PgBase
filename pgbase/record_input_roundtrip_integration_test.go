//go:build integration

package pgbase

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRecordInputRoundTripThroughAdminBatch(t *testing.T) {
	app := newPublicUsersApp(t, true)
	cookie, csrf := setupPublicUsersAdministrator(t, app)
	applyFieldVisibilityCollection(t, app, cookie, csrf, map[string]any{
		"operation": "create", "name": "import_items", "fields": []map[string]any{
			{"name": "amount", "type": "integer"},
			{"name": "data", "type": "jsonb"},
			{"name": "tags", "type": "jsonb", "options": map[string]any{"allowedValues": []string{"a", "b"}}, "default": []string{"a"}},
		},
	})
	const path = "/api/v1/collections/import_items/records"
	headers := map[string]string{"X-PgBase-CSRF": csrf}
	for _, body := range []string{
		`{"amount":"2","amount+":1}`,
		`{"amount":2.0000000000000001,"amount+":1}`,
		`{"amount+":null}`,
		`{"data":{"mass":1e131072}}`,
	} {
		response := publicUsersRequest(t, app, http.MethodPost, path, json.RawMessage(body), "", cookie, headers)
		assertPublicUsersStatus(t, response, http.StatusUnprocessableEntity)
	}
	created := publicUsersRequest(t, app, http.MethodPost, path, json.RawMessage(`{"amount":2,"data":{"mass":1e309}}`), "", cookie, headers)
	assertPublicUsersStatus(t, created, http.StatusCreated)
	type row struct {
		ID   string          `json:"id"`
		Tags json.RawMessage `json:"tags"`
		Data struct {
			Mass json.Number `json:"mass"`
		} `json:"data"`
		Amount int `json:"amount"`
	}
	var record row
	decodePublicUsersJSON(t, created, &record)
	if string(record.Tags) != `["a"]` || record.Data.Mass.String() != "1"+strings.Repeat("0", 309) {
		t.Fatalf("unexpected default or numeric value: %s", created.Body)
	}
	item := path + "/" + record.ID
	projected := publicUsersRequest(t, app, http.MethodGet, item+"?fields=id", nil, "", cookie, nil)
	assertPublicUsersStatus(t, projected, http.StatusOK)
	var fields map[string]any
	decodePublicUsersJSON(t, projected, &fields)
	if len(fields) != 1 || fields["id"] != record.ID {
		t.Fatalf("unexpected projection: %s", projected.Body)
	}
	list := publicUsersRequest(t, app, http.MethodGet, path+"?fields=id", nil, "", cookie, nil)
	assertPublicUsersStatus(t, list, http.StatusOK)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	decodePublicUsersJSON(t, list, &page)
	if len(page.Items) != 1 || len(page.Items[0]) != 1 || page.Items[0]["id"] != record.ID {
		t.Fatalf("unexpected projected list: %s", list.Body)
	}

	patch := publicUsersRequest(t, app, http.MethodPatch, item, json.RawMessage(`{"amount":"2","amount+":1}`), "", cookie, headers)
	assertPublicUsersStatus(t, patch, http.StatusUnprocessableEntity)
	batch := func(want int, bodies ...map[string]any) {
		t.Helper()
		var requests []map[string]any
		for _, body := range bodies {
			requests = append(requests, map[string]any{"method": "PUT", "url": item, "body": body})
		}
		response := publicUsersRequest(t, app, http.MethodPost, "/api/v1/collections/batch?fields=id", map[string]any{"requests": requests}, "", cookie, headers)
		assertPublicUsersStatus(t, response, want)
	}
	read := func(wantTags string) string {
		t.Helper()
		response := publicUsersRequest(t, app, http.MethodGet, item, nil, "", cookie, nil)
		assertPublicUsersStatus(t, response, http.StatusOK)
		record = row{}
		decodePublicUsersJSON(t, response, &record)
		if string(record.Tags) != wantTags || record.Amount != 2 {
			t.Fatalf("unexpected record: %s", response.Body)
		}
		return response.Header().Get("ETag")
	}
	batch(http.StatusUnprocessableEntity, map[string]any{"tags": nil}, map[string]any{"amount-": nil})
	if etag := read(`["a"]`); etag == "" || etag != created.Header().Get("ETag") {
		t.Fatalf("invalid edits changed ETag to %q", etag)
	}
	batch(http.StatusOK, map[string]any{"tags": nil})
	read("null")
	// The exported null must override the default on a new row too.
	copyResponse := publicUsersRequest(t, app, http.MethodPost, path, map[string]any{"tags": record.Tags}, "", cookie, headers)
	assertPublicUsersStatus(t, copyResponse, http.StatusCreated)
	var copyRow map[string]json.RawMessage
	decodePublicUsersJSON(t, copyResponse, &copyRow)
	if string(copyRow["tags"]) != "null" {
		t.Fatalf("reimported tags = %s", copyRow["tags"])
	}
}
