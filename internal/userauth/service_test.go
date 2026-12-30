package userauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type stubPasswords struct{}

func (stubPasswords) Hash(string) (string, error) { return "hash", nil }
func (stubPasswords) Verify(string, string) error { return nil }

func TestRegisterRejectsInvalidInputsBeforeDatabaseWork(t *testing.T) {
	s := NewService(nil, stubPasswords{}, []byte(strings.Repeat("s", 32)), time.Hour)
	for _, tc := range []struct{ name, email, password, address string }{
		{"email", "not an email", "correct horse battery", "client"},
		{"short password", "user@example.com", "too-short", "client"},
		{"oversized password", "user@example.com", strings.Repeat("x", maximumPasswordBytes+1), "client"},
		{"address", "user@example.com", "correct horse battery", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Register(context.Background(), tc.email, tc.password, tc.address)
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("Register error = %v, want ErrValidation", err)
			}
		})
	}
}

func TestNormalizeEmail(t *testing.T) {
	got, err := normalizeEmail(" User@Example.COM ")
	if err != nil {
		t.Fatal(err)
	}
	if got != "user@example.com" {
		t.Fatalf("normalized email = %q", got)
	}
	for _, v := range []string{"", "Name <user@example.com>", "ü@example.com", strings.Repeat("a", 255)} {
		if _, err := normalizeEmail(v); !errors.Is(err, ErrValidation) {
			t.Errorf("normalizeEmail(%q) error = %v", v, err)
		}
	}
}

func TestServiceCopiesSecretAndHashesTokensByDomain(t *testing.T) {
	secret := []byte(strings.Repeat("a", 32))
	s := NewService(nil, stubPasswords{}, secret, time.Hour)
	before := s.tokenHash("token")
	secret[0] = 'b'
	after := s.tokenHash("token")
	if !hmacEqual(before, after) {
		t.Fatal("service retained caller-owned secret")
	}
	if hmacEqual(s.tokenHash("token"), s.subjectHash("login", "network", "token")) {
		t.Fatal("token and limiter hashes share a domain")
	}
}

func TestValidateTokenRequiresCanonical256BitToken(t *testing.T) {
	valid := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := validateToken(valid); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	for _, v := range []string{"", "raw-token", valid + "="} {
		if err := validateToken(v); !errors.Is(err, ErrValidation) {
			t.Errorf("validateToken(%q)=%v", v, err)
		}
	}
}

func hmacEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var x byte
	for i := range a {
		x |= a[i] ^ b[i]
	}
	return x == 0
}

type candidatePasswords struct {
	stubPasswords
	hash, password string
	err            error
}

func (p *candidatePasswords) Verify(hash, password string) error {
	p.hash, p.password = hash, password
	return p.err
}

func TestVerifyPasswordCandidate(t *testing.T) {
	unexpected := errors.New("verifier unavailable")
	for _, tc := range []struct {
		name      string
		eligible  bool
		verifyErr error
		wantMatch bool
		wantErr   error
	}{
		{"real match", true, nil, true, nil},
		{"dummy match", false, nil, false, nil},
		{"real mismatch", true, ErrInvalidCredentials, false, nil},
		{"dummy failure", false, unexpected, false, unexpected},
		{"verifier failure", true, unexpected, false, unexpected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier := &candidatePasswords{err: tc.verifyErr}
			s := Service{passwords: verifier}
			matched, err := s.verifyPasswordCandidate("stored", "candidate", tc.eligible)
			if matched != tc.wantMatch || !errors.Is(err, tc.wantErr) {
				t.Fatalf("match = %v, err = %v", matched, err)
			}
			wantHash, wantPassword := "stored", "candidate"
			if !tc.eligible {
				wantHash, wantPassword = dummyPasswordHash, dummyPassword
			}
			if verifier.hash != wantHash || verifier.password != wantPassword {
				t.Fatal("incorrect credential pair sent to verifier")
			}
		})
	}
}

func TestSignInResultRequiresCommittedTransaction(t *testing.T) {
	commitFailure := errors.New("commit failed")
	challenge := &MFARequiredError{ChallengeToken: "challenge"}
	for _, tc := range []struct {
		name                    string
		txErr, authErr, wantErr error
		wantToken               string
	}{
		{"successful sign-in", nil, nil, nil, "issued"},
		{"uncommitted session", commitFailure, nil, commitFailure, ""},
		{"committed challenge", nil, challenge, challenge, ""},
		{"uncommitted challenge", commitFailure, challenge, commitFailure, ""},
		{"committed refusal", nil, ErrInvalidCredentials, ErrInvalidCredentials, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := signInResult{session: Session{RawToken: "issued"}, authErr: tc.authErr}
			got, err := result.resolve(tc.txErr)
			if !errors.Is(err, tc.wantErr) || got.RawToken != tc.wantToken {
				t.Fatalf("unexpected sign-in result, issued = %v, err = %v", got.RawToken != "", err)
			}
		})
	}
}
