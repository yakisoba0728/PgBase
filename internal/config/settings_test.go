package config

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestOptionalSettingsPreserveDefaultsAndParseCauses(t *testing.T) {
	for _, tc := range []struct {
		value              string
		set, want, invalid bool
	}{
		{"false", false, true, false},
		{"", true, true, false},
		{"invalid", true, true, true},
		{"false", true, false, false},
	} {
		target := true
		lookup := func(string) (string, bool) { return tc.value, tc.set }
		err := parseSetting(lookup, "PGBASE_AUTO_MIGRATE", &target, strconv.ParseBool)
		if target != tc.want || (err != nil) != tc.invalid {
			t.Errorf("raw=%q set=%t target=%t error=%v", tc.value, tc.set, target, err)
		}
		if err != nil && (!errors.Is(err, strconv.ErrSyntax) || !strings.HasPrefix(err.Error(), "PGBASE_AUTO_MIGRATE: ")) {
			t.Errorf("unexpected conversion error %v", err)
		}
	}
}

func TestSettingsStopAtFirstFailureAndDiscardPartialOptions(t *testing.T) {
	values := map[string]string{
		"PGBASE_DATABASE_URL":      "postgres://postgres:postgres@localhost/pgbase",
		"PGBASE_TOKEN_SECRET":      base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"PGBASE_FILES_MAX_BYTES":   "0",
		"PGBASE_SMTP_IMPLICIT_TLS": "not-for-diagnostics",
		"PGBASE_JOBS_ENABLED":      "invalid",
	}
	for _, tc := range []struct{ failAt, want, unread string }{
		{"PGBASE_FILES_MAX_BYTES", "PGBASE_FILES_MAX_BYTES: must be a positive integer", "PGBASE_SMTP_IMPLICIT_TLS"},
		{"PGBASE_SMTP_IMPLICIT_TLS", "PGBASE_SMTP_IMPLICIT_TLS: invalid boolean", "PGBASE_JOBS_ENABLED"},
	} {
		opts, err := LoadEnv(func(key string) (string, bool) {
			if key == tc.unread {
				t.Fatalf("read %s after invalid %s", key, tc.failAt)
			}
			v, ok := values[key]
			return v, ok
		})
		if err == nil || err.Error() != tc.want {
			t.Fatalf("first rejection = %v, want %q", err, tc.want)
		}
		if opts.DatabaseURL != "" || opts.TokenSecret != nil {
			t.Fatal("returned a partially loaded configuration")
		}
		delete(values, tc.failAt)
	}
}

func TestSelectedKeyErrorsUsePublicLabelOnly(t *testing.T) {
	const selector = "PRIVATE_KEY_LOCATION"
	for _, raw := range []string{"not-a-base64-value", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		values := map[string]string{
			"PGBASE_DATABASE_URL": "postgres://postgres:postgres@localhost/pgbase",
			"PGBASE_TOKEN_SECRET": base64.StdEncoding.EncodeToString(make([]byte, 32)),
			selector:              raw,
		}
		_, err := LoadEnvWithRuntimeSettingsEncryptionEnv(func(key string) (string, bool) {
			v, ok := values[key]
			return v, ok
		}, selector)
		if err == nil || !strings.HasPrefix(err.Error(), "runtime settings encryption key: ") ||
			strings.Contains(err.Error(), selector) || strings.Contains(err.Error(), raw) {
			t.Fatalf("selected key diagnostic = %v", err)
		}
	}
}
