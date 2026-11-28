//go:build integration

package userauth

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Password login tries the identity fields in policy order and checks the
// password against the first match only, so no identifier may match two
// accounts: identity values are unique across fields and against email.
func TestIdentityValuesAreUniqueAcrossFieldsAndEmail(t *testing.T) {
	s, sender := newBudgetEmailService(t)
	ctx := t.Context()
	realm := uuid.New()
	fields := []schema.FieldInput{{Name: "username", Type: schema.TypeText}, {Name: "nickname", Type: schema.TypeText}}
	if _, err := s.CreateAuthCollection(ctx, CreateAuthCollectionInput{ID: realm, Name: "cross_identity_" + realm.String()[:8], RegistrationEnabled: true, Fields: fields, Rules: AuthCollectionRules{Create: "true", Update: "true"}}); err != nil {
		t.Fatal(err)
	}
	setIdentityFields := func(identityFields ...string) error {
		t.Helper()
		administration, err := s.GetAuthAdministration(ctx, realm)
		if err != nil {
			t.Fatal(err)
		}
		administration.Policy.IdentityFields = identityFields
		administration.Policy.ETag = ""
		_, err = s.SetAuthPolicy(ctx, realm, administration.Policy)
		return err
	}
	if err := setIdentityFields("username", "nickname", "email"); err != nil {
		t.Fatal(err)
	}
	address := 0
	register := func(email, raw string) (Session, error) {
		address++
		return s.RegisterInCollectionWithFields(ctx, realm, email, "correct horse battery staple", fmt.Sprintf("cross-identity-%d", address), signupRawFields(t, raw))
	}

	victim, err := register("victim@example.test", `{"username":"victim"}`)
	if err != nil {
		t.Fatal(err)
	}
	boss, err := register("boss-mail@example.test", `{"username":"boss@example.test"}`)
	if err != nil {
		t.Fatal(err)
	}
	// A user's own email may also be their username.
	if _, err := register("self@example.test", `{"username":"self@example.test"}`); err != nil {
		t.Fatalf("own email as own username: %v", err)
	}

	for _, tc := range []struct {
		name    string
		attempt func() error
	}{
		{"username equal to another user's email", func() error {
			_, err := register("attacker1@example.test", `{"username":"victim@example.test"}`)
			return err
		}},
		{"username equal to another user's email in another case", func() error {
			_, err := register("attacker2@example.test", `{"username":"Victim@Example.test"}`)
			return err
		}},
		{"nickname equal to another user's username", func() error {
			_, err := register("attacker3@example.test", `{"nickname":"victim"}`)
			return err
		}},
		{"email equal to another user's username", func() error {
			_, err := register("Boss@example.test", `{}`)
			return err
		}},
		{"administrator create with a colliding nickname", func() error {
			_, err := s.CreateAuthRecord(ctx, realm, CreateAuthRecordInput{Email: "created@example.test", Password: "correct horse battery staple", Active: true, Fields: map[string]any{"nickname": "victim"}})
			return err
		}},
		{"profile nickname equal to another user's username", func() error {
			_, err := s.SetProfile(ctx, boss.User.ID, map[string]any{"nickname": "victim"})
			return err
		}},
		{"administrator email change to another user's username", func() error {
			email := "boss@example.test"
			_, err := s.UpdateAuthRecord(ctx, realm, victim.User.ID, UpdateAuthRecordInput{Email: &email})
			return err
		}},
	} {
		if err := tc.attempt(); !errors.Is(err, ErrConflict) {
			t.Errorf("%s = %v, want conflict", tc.name, err)
		}
	}

	if err := s.AdminRequestEmailChange(ctx, victim.User.ID, "boss@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmEmailChange(ctx, sender.token(t)); !errors.Is(err, ErrConflict) {
		t.Errorf("confirmed email change to another user's username = %v, want conflict", err)
	}

	for _, identity := range []string{"victim", "victim@example.test"} {
		session, err := s.LoginInCollection(ctx, realm, identity, "correct horse battery staple", "cross-identity-login")
		if err != nil || session.User.ID != victim.User.ID {
			t.Fatalf("login with %q reached %s: %v", identity, session.User.ID, err)
		}
	}

	// A collision across fields that are not both identity fields is
	// allowed, but makes the policy that would combine them ambiguous.
	if err := setIdentityFields("username", "email"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProfile(ctx, boss.User.ID, map[string]any{"nickname": "victim"}); err != nil {
		t.Fatalf("nickname outside the identity fields: %v", err)
	}
	if err := setIdentityFields("username", "email", "nickname"); !errors.Is(err, ErrConflict) {
		t.Fatalf("policy combining colliding fields = %v, want conflict", err)
	}
	if err := setIdentityFields("email", "username"); err != nil {
		t.Fatalf("reordering unambiguous identity fields: %v", err)
	}
}
