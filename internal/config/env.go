// Package config loads pgBase settings from environment variables.
package config

import (
	"encoding/base64"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/pgbase"
)

const runtimeSettingsEncryptionEnvSelector = "PGBASE_RUNTIME_SETTINGS_ENCRYPTION_ENV"
const defaultRuntimeSettingsEncryptionEnv = "PGBASE_RUNTIME_SETTINGS_ENCRYPTION_KEY"

var environmentName = regexp.MustCompile(`\A[A-Za-z_][A-Za-z0-9_]*\z`)

func LoadEnv(lookup func(string) (string, bool)) (pgbase.Options, error) {
	if configured, ok := value(lookup, runtimeSettingsEncryptionEnvSelector); ok {
		return LoadEnvWithRuntimeSettingsEncryptionEnv(lookup, configured)
	}
	return loadEnv(lookup, defaultRuntimeSettingsEncryptionEnv, false)
}

// LoadEnvWithRuntimeSettingsEncryptionEnv loads configuration using name as
// the environment variable that contains the base64 runtime-settings key.
func LoadEnvWithRuntimeSettingsEncryptionEnv(lookup func(string) (string, bool), name string) (pgbase.Options, error) {
	return loadEnv(lookup, name, true)
}

func loadEnv(lookup func(string) (string, bool), name string, requireRuntimeSettingsKey bool) (pgbase.Options, error) {
	if !environmentName.MatchString(name) {
		return pgbase.Options{}, fmt.Errorf("runtime settings encryption environment name is invalid")
	}
	databaseURL, ok := value(lookup, "PGBASE_DATABASE_URL")
	if !ok || databaseURL == "" {
		return pgbase.Options{}, fmt.Errorf("PGBASE_DATABASE_URL: is required")
	}

	encodedSecret, ok := value(lookup, "PGBASE_TOKEN_SECRET")
	if !ok || encodedSecret == "" {
		return pgbase.Options{}, fmt.Errorf("PGBASE_TOKEN_SECRET: is required")
	}
	tokenSecret, err := decodeKey(encodedSecret, "PGBASE_TOKEN_SECRET")
	if err != nil {
		return pgbase.Options{}, err
	}

	opts := pgbase.Options{DatabaseURL: databaseURL, TokenSecret: tokenSecret}
	encoded, configured := value(lookup, name)
	if requireRuntimeSettingsKey && (!configured || encoded == "") {
		return pgbase.Options{}, fmt.Errorf("runtime settings encryption key is required")
	}
	if configured && encoded != "" {
		opts.RuntimeSettingsEncryptionKey, err = decodeKey(encoded, "runtime settings encryption key")
		if err != nil {
			return pgbase.Options{}, err
		}
	}

	// Order is observable when several settings are invalid. Stop at the
	// first error and never return a partially configured Options value.
	for _, load := range []optionLoader{
		loadBackups, loadFiles, loadOAuth, loadEmail, loadJobs, loadServer,
		loadSQLConsole, loadPublicSettings, loadAccessSettings, loadDurations,
	} {
		if err := load(lookup, &opts); err != nil {
			return pgbase.Options{}, err
		}
	}

	var stopGracePeriod time.Duration
	stopGraceConfigured := false
	if raw, ok := value(lookup, "PGBASE_STOP_GRACE_PERIOD"); ok && raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return pgbase.Options{}, fmt.Errorf("PGBASE_STOP_GRACE_PERIOD: %w", err)
		}
		stopGracePeriod = parsed
		stopGraceConfigured = true
	}

	normalized, err := opts.Normalized()
	if err != nil {
		return pgbase.Options{}, fmt.Errorf("invalid pgBase configuration: %w", err)
	}
	if stopGraceConfigured && (stopGracePeriod < normalized.ShutdownTimeout || stopGracePeriod-normalized.ShutdownTimeout < 5*time.Second) {
		return pgbase.Options{}, fmt.Errorf("PGBASE_STOP_GRACE_PERIOD: must be at least PGBASE_SHUTDOWN_TIMEOUT plus 5s")
	}
	return normalized, nil
}

type optionLoader func(func(string) (string, bool), *pgbase.Options) error

func decodeKey(encoded, label string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%s: decode base64: %w", label, err)
	}
	if len(key) < 32 {
		return nil, fmt.Errorf("%s: must decode to at least 32 bytes", label)
	}
	return key, nil
}

func loadServer(lookup func(string) (string, bool), opts *pgbase.Options) error {
	javascript, err := LoadJavaScriptEnv(lookup)
	if err != nil {
		return err
	}
	opts.JavaScript = javascript
	if raw, ok := value(lookup, "PGBASE_HTTP_ADDRESS"); ok {
		opts.HTTPAddress = raw
	}
	return loadTLS(lookup, opts)
}

func loadPublicSettings(lookup func(string) (string, bool), opts *pgbase.Options) error {
	if raw, ok := value(lookup, "PGBASE_PUBLIC_DIR"); ok {
		opts.PublicDir = raw
	}
	if err := parseSetting(lookup, "PGBASE_PUBLIC_SPA_FALLBACK", &opts.PublicSPAFallback, strconv.ParseBool); err != nil {
		return err
	}
	if raw, ok := value(lookup, "PGBASE_SETUP_TOKEN"); ok {
		opts.SetupToken = raw
	}
	if err := parseSetting(lookup, "PGBASE_METRICS_TOKEN", &opts.MetricsToken, parseMetricsToken); err != nil {
		return err
	}
	return parseSetting(lookup, "PGBASE_PUBLIC_URL", &opts.PublicURL, parseOrigin)
}

func parseMetricsToken(raw string) ([]byte, error) {
	if len(raw) < 32 || len(raw) > 256 {
		return nil, fmt.Errorf("must contain between 32 and 256 bytes")
	}
	for _, character := range []byte(raw) {
		switch {
		case character >= 'a' && character <= 'z':
		case character >= 'A' && character <= 'Z':
		case character >= '0' && character <= '9':
		case character == '-', character == '_', character == '.', character == '~':
		default:
			return nil, fmt.Errorf("must use bearer-token-safe characters")
		}
	}

	return []byte(raw), nil
}

func loadAccessSettings(lookup func(string) (string, bool), opts *pgbase.Options) error {
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"PGBASE_ALLOW_INSECURE_DATABASE", &opts.AllowInsecureDatabase},
		{"PGBASE_USER_REGISTRATION", &opts.UserRegistrationEnabled},
		{"PGBASE_AUTO_MIGRATE", &opts.AutoMigrate},
	} {
		if err := parseSetting(lookup, setting.name, setting.target, strconv.ParseBool); err != nil {
			return err
		}
	}
	if raw, ok := value(lookup, "PGBASE_USER_MIGRATION_AUTO_RECORD_DIR"); ok {
		opts.UserMigrationAutoRecordDirectory = raw
	}
	if err := parseSetting(lookup, "PGBASE_TRUSTED_PROXIES", &opts.TrustedProxies, parsePrefixes); err != nil {
		return err
	}
	return parseSetting(lookup, "PGBASE_CORS_ALLOWED_ORIGINS", &opts.CORSAllowedOrigins, parseOrigins)
}

func loadDurations(lookup func(string) (string, bool), opts *pgbase.Options) error {
	for _, setting := range []struct {
		name   string
		target *time.Duration
	}{
		{"PGBASE_ADMIN_SESSION_TTL", &opts.AdminSessionTTL},
		{"PGBASE_STATEMENT_TIMEOUT", &opts.StatementTimeout},
		{"PGBASE_SHUTDOWN_TIMEOUT", &opts.ShutdownTimeout},
		{"PGBASE_SCHEMA_APPLY_TIMEOUT", &opts.SchemaApplyTimeout},
		{"PGBASE_REALTIME_OUTBOX_RETENTION", &opts.Operations.RealtimeOutboxRetention},
	} {
		if err := parseSetting(lookup, setting.name, setting.target, time.ParseDuration); err != nil {
			return err
		}
	}
	return nil
}

func value(lookup func(string) (string, bool), key string) (string, bool) {
	if lookup == nil {
		return "", false
	}
	return lookup(key)
}

// parseSetting preserves defaults for empty or omitted optional settings.
// Parse into a temporary so failed conversions never change the destination.
func parseSetting[T any](lookup func(string) (string, bool), key string, target *T, parse func(string) (T, error)) error {
	raw, ok := value(lookup, key)
	if !ok || raw == "" {
		return nil
	}
	parsed, err := parse(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*target = parsed
	return nil
}

func parsePrefixes(raw string) ([]netip.Prefix, error) {
	parts := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil || prefix != prefix.Masked() || prefix.Bits() == 0 {
			return nil, fmt.Errorf("invalid CIDR prefix %q", part)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func parseOrigins(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		origin, err := parseOrigin(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		origins = append(origins, origin.String())
	}
	return origins, nil
}

func parseOrigin(raw string) (*url.URL, error) {
	if strings.Contains(raw, "#") {
		return nil, fmt.Errorf("must not include a path, query, or fragment")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("must use http or https")
	}
	if parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return nil, fmt.Errorf("must be an origin")
	}
	if parsed.Path != "" || parsed.RawPath != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("must not include a path, query, or fragment")
	}
	if strings.Contains(parsed.Host, "*") {
		return nil, fmt.Errorf("must not contain a wildcard")
	}
	// Browsers send a lowercase host without the default port, so a value
	// such as https://Host.example:443 is stored as https://host.example.
	return api.CanonicalOrigin(parsed), nil
}
