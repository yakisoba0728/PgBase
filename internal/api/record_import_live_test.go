//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

// TestRecordImportBatchContract pins the server behavior the administrator
// "Import JSON" action relies on: rows of a records export replayed through
// the generic batch envelope keep their ids and exact values, POST creates
// replay under their Idempotency-Key, PUT upserts update or create by id, a
// refused row rolls its whole chunk back, and `fields=id` keeps responses small.
func TestRecordImportBatchContract(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.New(pool, nil).Up(ctx); err != nil {
		t.Fatal(err)
	}
	administrator := validSession().Administrator
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.admins
		(id, email, password_hash, active, created_at, updated_at)
		values ($1, $2, 'test', true, current_timestamp, current_timestamp)`, administrator.ID, administrator.Email); err != nil {
		t.Fatal(err)
	}
	schemas := schema.NewService(pool, &schema.Cache{}, nil)
	apply := func(input schema.CreateCollectionInput) {
		t.Helper()
		plan, err := schemas.Preview(ctx, schema.NewCreateChange(input))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := schemas.Apply(ctx, schema.LegacyApply(schema.NewCreateChange(input), plan, administrator.ID)); err != nil {
			t.Fatal(err)
		}
	}
	apply(schema.CreateCollectionInput{Name: "import_people", RecordID: &schema.RecordIDPolicy{Kind: schema.RecordIDText}, Fields: []schema.FieldInput{
		{Name: "name", Type: schema.TypeText, Required: true},
	}})
	apply(schema.CreateCollectionInput{Name: "import_items", Fields: []schema.FieldInput{
		{Name: "title", Type: schema.TypeText, Required: true},
		{Name: "big", Type: schema.TypeBigInt},
		{Name: "amount", Type: schema.TypeNumeric},
		{Name: "payload", Type: schema.TypeJSONB},
		{Name: "owner", Type: schema.TypeRelation, Relation: &schema.RelationInput{
			TargetCollection: "import_people", Cardinality: schema.RelationSingle, OnDelete: schema.RelationRestrict,
		}},
	}})

	records := recordops.NewService(pool, schemas, []byte("0123456789abcdef0123456789abcdef"), nil, nil, nil)
	handler := mustRouter(t, recordTestDependencies(&fakeAdminAuth{authenticateAdmin: administrator}, records))
	send := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, authenticatedRecordRequest(http.MethodPost, "/api/v1/collections/batch?fields=id", body, true))
		return response
	}
	count := func(table string) int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from app.`+table).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// Text ids are exact strings; the relation target is referenced by its raw id.
	people := `{"requests":[{"method":"POST","url":"/api/v1/collections/import_people/records","body":{"id":"ada000000000001","name":"Ada"},"headers":{"Idempotency-Key":"pgbase-import-people-0000"}}]}`
	if response := send(people); response.Code != http.StatusOK {
		t.Fatalf("people import = %d: %s", response.Code, response.Body.String())
	}

	const first = "019551d0-e9c0-7000-8000-000000000001"
	const second = "019551d0-e9c0-7000-8000-000000000002"
	creates := `{"requests":[` +
		`{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"id":"` + first + `","title":"one","big":"9223372036854775807","amount":"12345678901234567890.123456789","payload":{"n":123456789012345678901234567890,"f":0.1000000000000000055511151231257827},"owner":"ada000000000001"},"headers":{"Idempotency-Key":"pgbase-import-items-0000"}},` +
		`{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"id":"` + second + `","title":"two","owner":null},"headers":{"Idempotency-Key":"pgbase-import-items-0001"}}` +
		`]}`
	created := send(creates)
	if created.Code != http.StatusOK {
		t.Fatalf("create chunk = %d: %s", created.Code, created.Body.String())
	}
	var result struct {
		Results []struct {
			Status int            `json:"status"`
			Body   map[string]any `json:"body"`
		} `json:"results"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 2 || result.Results[0].Status != http.StatusCreated || result.Results[0].Body["id"] != first || len(result.Results[0].Body) != 1 {
		t.Fatalf("create results are not id-only: %s", created.Body.String())
	}
	// A lost response is retried with the same keys and bodies: it replays instead of duplicating or conflicting.
	if replay := send(creates); replay.Code != http.StatusOK {
		t.Fatalf("create replay = %d: %s", replay.Code, replay.Body.String())
	}
	if rows := count("import_items"); rows != 2 {
		t.Fatalf("replayed chunk stored %d rows, want 2", rows)
	}

	stored := httptest.NewRecorder()
	handler.ServeHTTP(stored, authenticatedRecordRequest(http.MethodGet, "/api/v1/collections/import_items/records/"+first, "", true))
	if stored.Code != http.StatusOK {
		t.Fatalf("read imported record = %d: %s", stored.Code, stored.Body.String())
	}
	text := stored.Body.String()
	for _, exact := range []string{`"big":"9223372036854775807"`, `"amount":"12345678901234567890.123456789"`, `123456789012345678901234567890`, `"owner":"ada000000000001"`} {
		if !strings.Contains(text, exact) {
			t.Fatalf("imported record lost %s: %s", exact, text)
		}
	}

	// Upsert by id: an existing id is updated in place, a missing id is created with that id.
	const third = "019551d0-e9c0-7000-8000-000000000003"
	upserts := `{"requests":[` +
		`{"method":"PUT","url":"/api/v1/collections/import_items/records/` + first + `","body":{"title":"one again"}},` +
		`{"method":"PUT","url":"/api/v1/collections/import_items/records/` + third + `","body":{"title":"three"}}` +
		`]}`
	if response := send(upserts); response.Code != http.StatusOK {
		t.Fatalf("upsert chunk = %d: %s", response.Code, response.Body.String())
	}
	var title string
	if err := pool.QueryRow(ctx, `select title from app.import_items where id = $1`, first).Scan(&title); err != nil || title != "one again" {
		t.Fatalf("upsert of an existing id: title=%q err=%v", title, err)
	}
	if rows := count("import_items"); rows != 3 {
		t.Fatalf("upsert of a missing id stored %d rows, want 3", rows)
	}

	// One refused row rolls back every row of its chunk, so the importer can resume at the chunk's first row.
	const fourth = "019551d0-e9c0-7000-8000-000000000004"
	refused := send(`{"requests":[` +
		`{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"id":"` + fourth + `","title":"four"}},` +
		`{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"id":"` + first + `","title":"duplicate"}}` +
		`]}`)
	if refused.Code != http.StatusConflict {
		t.Fatalf("duplicate id chunk = %d: %s", refused.Code, refused.Body.String())
	}
	if rows := count("import_items"); rows != 3 {
		t.Fatalf("refused chunk kept %d rows, want 3", rows)
	}
	invalid := send(`{"requests":[{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"title":"bad","big":12}}]}`)
	if invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("type mismatch chunk = %d: %s", invalid.Code, invalid.Body.String())
	}
	assertErrorCode(t, invalid.Body.Bytes(), "validation_failed")
	// System timestamps are not writable fields; the importer leaves them out.
	stamped := send(`{"requests":[{"method":"POST","url":"/api/v1/collections/import_items/records","body":{"title":"stamped","created_at":"2026-01-01T00:00:00Z"}}]}`)
	if stamped.Code != http.StatusUnprocessableEntity {
		t.Fatalf("created_at input = %d: %s", stamped.Code, stamped.Body.String())
	}
}
