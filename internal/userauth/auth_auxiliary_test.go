package userauth

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAuthAuxiliaryQueriesKeepCollectionAndUserScope(t *testing.T) {
	s := Service{secret: bytes.Repeat([]byte{1}, 32)}
	q := AuthAuxiliaryQuery{
		CollectionID: uuid.New(), UserID: uuid.New(), ID: uuid.New(),
		Provider: "test-provider", Fingerprint: "origin.example",
	}
	for _, tc := range []struct {
		kind, collectionColumn, extraColumn string
	}{
		{"externalAuths", "x.auth_collection_id", "x.provider"},
		{"mfas", "u.auth_collection_id", ""},
		{"otps", "x.auth_collection_id", ""},
		{"authOrigins", "u.auth_collection_id", "x.fingerprint_hash"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			q := q
			q.Kind = tc.kind
			query, args, err := s.authAuxiliarySQL(q)
			if err != nil {
				t.Fatal(err)
			}
			if len(args) < 3 || args[0] != q.CollectionID || args[1] != q.UserID || args[2] != q.ID || !strings.Contains(query, tc.collectionColumn+"=$1 and x.user_id=$2 and x.id=$3") {
				t.Fatalf("scope missing from %s", query)
			}
			if strings.Contains(query, q.Provider) || strings.Contains(query, q.Fingerprint) {
				t.Fatal("filter value was interpolated into SQL")
			}
			if tc.extraColumn == "" {
				if len(args) != 3 {
					t.Fatal("inapplicable filters applied")
				}
				return
			}
			if len(args) != 4 || !strings.Contains(query, tc.extraColumn+"=$4") {
				t.Fatalf("missing auxiliary predicate in %s", query)
			}
			if tc.kind == "authOrigins" {
				hash, ok := args[3].([]byte)
				if !ok || !bytes.Equal(hash, s.subjectHash("auth-origin", "network", q.Fingerprint)) {
					t.Fatal("origin filter did not use the stored fingerprint")
				}
			} else if args[3] != q.Provider {
				t.Fatal("provider filter changed")
			}
		})
	}
	if _, _, err := s.authAuxiliarySQL(AuthAuxiliaryQuery{Kind: "unknown"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown auxiliary source: %v", err)
	}
}
