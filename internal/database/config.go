package database

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const minimumPoolConnections int32 = 4

// backgroundPoolHeadroom is the number of pool connections set aside for the
// background loops (outbox delivery, file maintenance, cleaners, samplers,
// schema operations, the listener's reconnect) that can hold a connection at
// the same moment as request handlers.
const backgroundPoolHeadroom = 8

// maximumDefaultPoolConnections caps the derived default so a large host does
// not claim most of PostgreSQL's default max_connections=100 by itself. An
// explicit pool_max_conns is never capped.
const maximumDefaultPoolConnections = 64

// DefaultPoolConnections is the pool size used when the database URL omits
// pool_max_conns: two connections per schedulable CPU for request work plus the
// background headroom, at most 64. gomaxprocs is runtime.GOMAXPROCS(0), which
// follows a container's CPU limit.
func DefaultPoolConnections(gomaxprocs int) int32 {
	return int32(min(2*max(gomaxprocs, 1)+backgroundPoolHeadroom, maximumDefaultPoolConnections))
}

// RecommendedMinimumPoolConnections is the smallest pool that still leaves one
// request connection per schedulable CPU beside the background headroom. A
// smaller pool queues requests behind background work under load.
func RecommendedMinimumPoolConnections(gomaxprocs int) int32 {
	return int32(min(max(gomaxprocs, 1)+backgroundPoolHeadroom, maximumDefaultPoolConnections))
}

var errPoolConfiguration = errors.New("parse PostgreSQL pool configuration")

func configureSession(
	ctx context.Context,
	exec func(context.Context, string, ...any) (pgconn.CommandTag, error),
	statementTimeout time.Duration,
) error {
	// Pin object resolution before running any SQL that resolves a function or
	// relation. All application relations are schema-qualified; pg_catalog is
	// the only implicit namespace a pooled session needs.
	for _, setting := range []struct{ sql, operation string }{
		{"set search_path = pg_catalog", "set safe search path"},
		{"set application_name = 'pgbase'", "set application name"},
		{"set timezone = 'UTC'", "set timezone"},
	} {
		if _, err := exec(ctx, setting.sql); err != nil {
			return fmt.Errorf("%s: %w", setting.operation, err)
		}
	}
	// Apply the caller's request timeout last so an intentionally tiny value
	// cannot cancel the remaining connection initialization commands.
	if _, err := exec(ctx, "select pg_catalog.set_config('statement_timeout', $1, false)", postgresDuration(statementTimeout)); err != nil {
		return fmt.Errorf("set statement timeout: %w", err)
	}
	return nil
}

func parsePoolConfig(databaseURL string, allowInsecure bool) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPoolConfiguration, err)
	}
	if !poolMaxConnsSpecified(databaseURL) {
		config.MaxConns = DefaultPoolConnections(runtime.GOMAXPROCS(0))
	}
	if config.MaxConns < minimumPoolConnections {
		return nil, fmt.Errorf("%w: pool_max_conns must be at least %d", errPoolConfiguration, minimumPoolConnections)
	}
	if err := validateDatabaseTransport(config, allowInsecure); err != nil {
		return nil, fmt.Errorf("%w: %w", errPoolConfiguration, err)
	}
	return config, nil
}

// poolMaxConnsSpecified reports whether the connection string sets
// pool_max_conns itself. Without it pgxpool substitutes max(4, NumCPU), and
// NumCPU ignores a container's CPU quota.
func poolMaxConnsSpecified(connString string) bool {
	if strings.HasPrefix(connString, "postgres://") || strings.HasPrefix(connString, "postgresql://") {
		_, rawQuery, ok := strings.Cut(connString, "?")
		if !ok {
			return false
		}
		rawQuery, _, _ = strings.Cut(rawQuery, "#")
		query, err := url.ParseQuery(rawQuery)
		// ParseConfig already accepted the string. If this simpler parse
		// disagrees, keep what pgx parsed instead of overriding it.
		return err != nil || query.Has("pool_max_conns")
	}
	return keywordPoolMaxConns.MatchString(connString)
}

var keywordPoolMaxConns = regexp.MustCompile(`(?:^|\s)pool_max_conns\s*=`)

func validateDatabaseTransport(config *pgxpool.Config, allowInsecure bool) error {
	if allowInsecure {
		return nil
	}
	if config == nil || config.ConnConfig == nil {
		return fmt.Errorf("database connection configuration is missing")
	}
	if !databaseTargetUsesVerifiedTLS(config.ConnConfig.Host, config.ConnConfig.Port, config.ConnConfig.TLSConfig) {
		return fmt.Errorf("remote PostgreSQL must use sslmode=verify-full; insecure transport is allowed only by explicit development policy")
	}
	for _, fallback := range config.ConnConfig.Fallbacks {
		if fallback == nil || !databaseTargetUsesVerifiedTLS(fallback.Host, fallback.Port, fallback.TLSConfig) {
			return fmt.Errorf("every remote PostgreSQL fallback must use sslmode=verify-full; insecure transport is allowed only by explicit development policy")
		}
	}
	return nil
}

func databaseTargetUsesVerifiedTLS(host string, port uint16, tlsConfig *tls.Config) bool {
	if network, _ := pgconn.NetworkAddress(host, port); network == "unix" {
		return true
	}
	hostname := strings.TrimSuffix(strings.ToLower(host), ".")
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") {
		return true
	}
	if address, err := netip.ParseAddr(hostname); err == nil && address.Unmap().IsLoopback() {
		return true
	}
	return tlsConfig != nil && !tlsConfig.InsecureSkipVerify && tlsConfig.ServerName != ""
}

// postgresDuration avoids Go's duration units (for example "1m30s" and
// "100µs") that PostgreSQL does not accept. A unitless PostgreSQL timeout is
// milliseconds; rounding up keeps a positive sub-millisecond Go duration from
// accidentally disabling the timeout.
func postgresDuration(duration time.Duration) string {
	milliseconds := duration / time.Millisecond
	if duration%time.Millisecond != 0 {
		milliseconds++
	}
	return strconv.FormatInt(int64(milliseconds), 10)
}
