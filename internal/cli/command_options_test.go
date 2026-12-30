package cli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
)

func TestServeOptionsDistinguishOmittedAndExplicitOverrides(t *testing.T) {
	base := migrationEnv("postgres://postgres:postgres@localhost/pgbase")
	settings := map[string]string{
		"PGBASE_PUBLIC_DIR":          t.TempDir(),
		"PGBASE_PUBLIC_SPA_FALLBACK": "true",
		"PGBASE_HTTPS_ADDRESS":       "127.0.0.1:8443",
		"PGBASE_ACME_HOSTS":          "old.example.test",
		"PGBASE_ACME_CACHE_DIR":      t.TempDir(),
		"PGBASE_ACME_HTTP_ADDRESS":   "127.0.0.1:8080",
	}
	env := func(name string) (string, bool) {
		if v, ok := settings[name]; ok {
			return v, true
		}
		return base(name)
	}

	options, err := parseServeOptions([]string{
		"--public-dir=", "--public-spa-fallback=false",
		"--https-address", "127.0.0.1:9443",
		"--acme-hosts", "first.example.test", "--acme-hosts=one.example.test,two.example.test",
	}, env)
	if err != nil {
		t.Fatal(err)
	}
	if options.PublicDir != "" || options.PublicSPAFallback {
		t.Fatal("explicit empty directory or false SPA fallback was ignored")
	}
	tls := options.TLS
	if tls == nil || tls.Address != "127.0.0.1:9443" || !slices.Equal(tls.ACMEHosts, []string{"one.example.test", "two.example.test"}) ||
		tls.ACMECacheDirectory != settings["PGBASE_ACME_CACHE_DIR"] || tls.HTTPChallengeAddress != settings["PGBASE_ACME_HTTP_ADDRESS"] {
		t.Fatalf("partial TLS override = %+v", tls)
	}

	unchanged, err := parseServeOptions(nil, env)
	if err != nil {
		t.Fatal(err)
	}
	if !unchanged.PublicSPAFallback || unchanged.PublicDir != settings["PGBASE_PUBLIC_DIR"] || unchanged.TLS == nil ||
		!slices.Equal(unchanged.TLS.ACMEHosts, []string{"old.example.test"}) {
		t.Fatal("a previous invocation changed the environment defaults")
	}
	defaults, err := parseServeOptions(nil, base)
	if err != nil || defaults.TLS != nil || defaults.JavaScript != nil {
		t.Fatalf("omitted flags enabled optional subsystems, error = %v", err)
	}
	if _, err := parseServeOptions([]string{"--encryption-env="}, base); err == nil {
		t.Fatal("explicit empty encryption selector accepted")
	}
}

func TestCommandFlagsRejectExtraArgumentsBeforeReadingEnvironmentOrInput(t *testing.T) {
	const unexpected = "unprinted-positional-value"
	for _, args := range [][]string{
		{"admin", "create", "--email=a@example.test", "--password-stdin"},
		{"admin", "otp", "enable", "--email=a@example.test", "--secret-stdin"},
		{"doctor", "--json"}, {"serve"}, {"version", "--json"},
		{"update", "check"}, {"update", "apply"}, {"update", "status"}, {"update", "rollback"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			input := strings.NewReader("keep me\n")
			var stdout, stderr bytes.Buffer
			env := func(key string) (string, bool) {
				t.Fatalf("unexpected lookup %q", key)
				return "", false
			}
			exit := Execute(context.Background(), append(args, unexpected), env, testIO(input, &stdout, &stderr))
			if exit != 2 || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "pgbase: usage: pgbase ") ||
				strings.Contains(stderr.String(), unexpected) || input.Len() != len("keep me\n") {
				t.Fatalf("exit=%d stdout=%q stderr=%q input left=%d", exit, stdout.String(), stderr.String(), input.Len())
			}
		})
	}
}
