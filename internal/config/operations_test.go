package config

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestLoadEnvReadsRealtimeOutboxRetention(t *testing.T) {
	load := func(retention string) (time.Duration, error) {
		env := map[string]string{
			"PGBASE_DATABASE_URL": "postgres://postgres:postgres@localhost/pgbase",
			"PGBASE_TOKEN_SECRET": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		}
		if retention != "" {
			env["PGBASE_REALTIME_OUTBOX_RETENTION"] = retention
		}
		options, err := LoadEnv(func(key string) (string, bool) {
			value, ok := env[key]
			return value, ok
		})
		return options.Operations.RealtimeOutboxRetention, err
	}
	if got, err := load(""); err != nil || got != 7*24*time.Hour {
		t.Fatalf("default retention=%s error=%v", got, err)
	}
	if got, err := load("72h"); err != nil || got != 72*time.Hour {
		t.Fatalf("configured retention=%s error=%v", got, err)
	}
	if _, err := load("23h"); err == nil || !strings.Contains(err.Error(), "RealtimeOutboxRetention") {
		t.Fatalf("retention below the replay window error = %v", err)
	}
	if _, err := load("soon"); err == nil || !strings.Contains(err.Error(), "PGBASE_REALTIME_OUTBOX_RETENTION") {
		t.Fatalf("unparseable retention error = %v", err)
	}
}
