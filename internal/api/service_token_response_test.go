package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/serviceauth"
)

func TestServiceTokenResponseCarriesLastUse(t *testing.T) {
	used := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	token := serviceauth.Token{ID: uuid.New(), Name: "worker", Active: true, ExpiresAt: used.Add(time.Hour), CreatedAt: used.Add(-time.Hour), Scopes: []serviceauth.Scope{}}
	never, err := json.Marshal(tokenResponse(token))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(never), "lastUsedAt") {
		t.Fatalf("unused token reports a last use: %s", never)
	}
	token.LastUsedAt = &used
	body, err := json.Marshal(tokenResponse(token))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"lastUsedAt":"2026-11-29T01:02:03Z"`) {
		t.Fatalf("token response = %s", body)
	}
}
