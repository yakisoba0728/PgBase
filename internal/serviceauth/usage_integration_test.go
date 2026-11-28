//go:build integration

package serviceauth

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/migrate"
	"github.com/yakisoba0728/PgBase/internal/testutil"
)

func TestAuthenticateRecordsThrottledLastUse(t *testing.T) {
	ctx := context.Background()
	pool, err := database.Open(ctx, testutil.NewDatabase(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate.New(pool, slog.New(slog.NewTextHandler(io.Discard, nil))).Up(ctx); err != nil {
		t.Fatal(err)
	}
	collection := uuid.New()
	if _, err := pool.Exec(ctx, `insert into pgbase_meta.collections(id,name,table_name,status,created_at,updated_at) values($1,'usage_scope','usage_scope','active',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`, collection); err != nil {
		t.Fatal(err)
	}
	service := NewService(pool, []byte("0123456789abcdef0123456789abcdef"))
	used, err := service.Issue(ctx, "used", time.Hour, []Scope{{collection, "read"}})
	if err != nil {
		t.Fatal(err)
	}
	idle, err := service.Issue(ctx, "idle", time.Hour, []Scope{{collection, "read"}})
	if err != nil {
		t.Fatal(err)
	}
	lastUsed := func(id uuid.UUID) *time.Time {
		t.Helper()
		tokens, _, err := service.List(ctx, ListOptions{ID: id})
		if err != nil || len(tokens) != 1 {
			t.Fatalf("list %s = %+v, %v", id, tokens, err)
		}
		return tokens[0].LastUsedAt
	}
	if lastUsed(used.ID) != nil {
		t.Fatal("a fresh token reports a last use")
	}
	if _, err := service.Authenticate(ctx, used.RawToken); err != nil {
		t.Fatal(err)
	}
	first := lastUsed(used.ID)
	if first == nil || lastUsed(idle.ID) != nil {
		t.Fatalf("last use after one request: used=%v idle=%v", first, lastUsed(idle.ID))
	}
	// Move the stored use back so a second write would be visible, then
	// authenticate again inside the throttle interval: nothing is written.
	if _, err := pool.Exec(ctx, `update pgbase_meta.service_token_usage set last_used_at=last_used_at-interval '10 minutes' where token_id=$1`, used.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, used.RawToken); err != nil {
		t.Fatal(err)
	}
	throttled := lastUsed(used.ID)
	if throttled == nil || !throttled.Equal(first.Add(-10*time.Minute)) {
		t.Fatalf("throttled use rewrote last use: first=%v now=%v", first, throttled)
	}
	// Once the interval has passed in this process the use is written again.
	service.usage.mu.Lock()
	service.usage.last[used.ID] = time.Now().Add(-2 * usageInterval)
	service.usage.mu.Unlock()
	if _, err := service.Authenticate(ctx, used.RawToken); err != nil {
		t.Fatal(err)
	}
	if refreshed := lastUsed(used.ID); refreshed == nil || !refreshed.After(*throttled) {
		t.Fatalf("use after the interval was not recorded: %v", refreshed)
	}

	// Recording use never waits on the token row: an operation transaction
	// holding Authorize's share lock and a pending revocation do not block it.
	principal, err := service.Authenticate(ctx, idle.RawToken)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := service.Authorize(ctx, tx, principal.Subject, collection, "read"); err != nil {
		t.Fatal(err)
	}
	// The same row lock a concurrent Revoke takes.
	if _, err := tx.Exec(ctx, `update pgbase_meta.service_tokens set active=false,revoked_at=CURRENT_TIMESTAMP where id=$1`, idle.ID); err != nil {
		t.Fatal(err)
	}
	service.usage.mu.Lock()
	delete(service.usage.last, idle.ID)
	service.usage.mu.Unlock()
	if _, err := pool.Exec(ctx, `delete from pgbase_meta.service_token_usage where token_id=$1`, idle.ID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	service.recordUse(ctx, idle.ID)
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("recording use waited %s on the locked token row", elapsed)
	}
	if err := tx.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
		t.Fatal(err)
	}
	if lastUsed(idle.ID) == nil {
		t.Fatal("use recorded beside a locked token row was lost")
	}
}

func TestUsageThrottleStaysBounded(t *testing.T) {
	var throttle usageThrottle
	now := time.Now()
	for range maximumTrackedTokens + 10 {
		if !throttle.due(uuid.New(), now) {
			t.Fatal("a new token was throttled")
		}
	}
	if len(throttle.last) > maximumTrackedTokens {
		t.Fatalf("throttle tracks %d tokens", len(throttle.last))
	}
	id := uuid.New()
	if !throttle.due(id, now) || throttle.due(id, now.Add(usageInterval-time.Second)) || !throttle.due(id, now.Add(usageInterval)) {
		t.Fatal("throttle interval not applied")
	}
}
