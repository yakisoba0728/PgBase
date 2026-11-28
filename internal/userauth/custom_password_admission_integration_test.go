//go:build integration

package userauth

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Custom password fields on an auth collection are hashed with Argon2id
// (64 MiB) like the account password, so they go through the same
// fail-fast KDF admission: with every slot busy the request is refused
// before hashing and nothing is stored.
func TestCustomAuthPasswordFieldsUseKDFAdmission(t *testing.T) {
	pool := newUserAuthPool(t)
	service := NewService(pool, stubPasswords{}, []byte("0123456789abcdef0123456789abcdef"), time.Hour)
	ctx := context.Background()
	collectionID := uuid.New()
	fields := []schema.FieldInput{
		{Name: "display_name", Type: schema.TypeText},
		{Name: "recovery_pin", Type: schema.TypePassword},
	}
	if _, err := service.CreateAuthCollection(ctx, CreateAuthCollectionInput{ID: collectionID, Name: "pins_" + collectionID.String()[:8], RegistrationEnabled: true, Fields: fields}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pgbase_meta.auth_collections set update_rule='true' where id=$1`, collectionID); err != nil {
		t.Fatal(err)
	}
	record, err := service.CreateAuthRecord(ctx, collectionID, CreateAuthRecordInput{Email: "pin-admission@example.test", Password: "correct horse battery staple", Active: true, Fields: map[string]any{"display_name": "Ada"}})
	if err != nil {
		t.Fatal(err)
	}

	saturate := func() func() {
		for range cap(service.passwordSlots) {
			service.passwordSlots <- struct{}{}
		}
		return func() {
			for range cap(service.passwordSlots) {
				<-service.passwordSlots
			}
		}
	}
	storedPin := func() any {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, `select attributes from pgbase_meta.user_auth_profiles where user_id=$1`, record.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var stored map[string]any
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		return stored["recovery_pin"]
	}

	release := saturate()
	_, profileErr := service.SetProfile(ctx, record.ID, map[string]any{"recovery_pin": "1234"})
	_, updateErr := service.UpdateAuthRecord(ctx, collectionID, record.ID, UpdateAuthRecordInput{Fields: map[string]any{"recovery_pin": "1234"}})
	_, authorizedErr := service.UpdateAuthorizedAuthRecord(ctx, collectionID, record.ID, record.ID, UpdateAuthRecordInput{Fields: map[string]any{"recovery_pin": "1234"}})
	_, createErr := service.CreateAuthRecord(ctx, collectionID, CreateAuthRecordInput{Email: "pin-admission-2@example.test", Password: "correct horse battery staple", Active: true, Fields: map[string]any{"recovery_pin": "1234"}})
	// An invalid value is refused as invalid, without waiting for a slot.
	_, invalidErr := service.SetProfile(ctx, record.ID, map[string]any{"recovery_pin": 1234})
	release()

	for name, err := range map[string]error{"profile": profileErr, "admin update": updateErr, "authorized update": authorizedErr, "admin create": createErr} {
		if !errors.Is(err, ErrRateLimited) {
			t.Errorf("%s with saturated KDF admission = %v, want rate limited", name, err)
		}
	}
	if !errors.Is(invalidErr, ErrValidation) {
		t.Errorf("invalid custom password = %v, want validation error", invalidErr)
	}
	if pin := storedPin(); pin != nil {
		t.Fatalf("refused requests stored a custom password: %v", pin)
	}
	var created int
	if err := pool.QueryRow(ctx, `select count(*) from pgbase_meta.users where email='pin-admission-2@example.test'`).Scan(&created); err != nil || created != 0 {
		t.Fatalf("refused create stored %d records (err=%v)", created, err)
	}

	if _, err := service.SetProfile(ctx, record.ID, map[string]any{"recovery_pin": "1234"}); err != nil {
		t.Fatalf("profile with a free KDF slot: %v", err)
	}
	if pin, ok := storedPin().(string); !ok || pin == "1234" {
		t.Fatalf("stored custom password = %v, want a hash", storedPin())
	}
}
