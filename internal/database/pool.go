package database

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Pool struct {
	inner     *pgxpool.Pool
	closeOnce sync.Once
	closeDone chan struct{}

	coordinationMu     sync.Mutex
	coordination       *pgxpool.Pool
	coordinationSlots  chan struct{}
	coordinationClosed bool
}

// Begin starts a caller-owned transaction on an acquired pooled connection.
// The caller must commit or roll it back to release the connection.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if p == nil || p.inner == nil {
		return nil, errors.New("database pool is unavailable")
	}
	return p.inner.Begin(ctx)
}

// PoolStats is a point-in-time snapshot of every statistic exposed by pgxpool.
// Keeping this type independent of pgx lets observability code collect pool
// metrics without gaining access to the underlying pool or its configuration.
type PoolStats struct {
	AcquireCount            int64
	AcquireDuration         time.Duration
	AcquiredConns           int32
	CanceledAcquireCount    int64
	ConstructingConns       int32
	EmptyAcquireCount       int64
	EmptyAcquireWaitTime    time.Duration
	IdleConns               int32
	MaxConns                int32
	MaxIdleDestroyCount     int64
	MaxLifetimeDestroyCount int64
	NewConnsCount           int64
	TotalConns              int32
}

// Open constructs a pool under the secure transport policy. Existing callers
// omit allowInsecureTransport and get the fail-closed default; the optional
// fourth argument is only for the explicit development policy loaded by the
// application boundary.
func Open(
	ctx context.Context,
	databaseURL string,
	statementTimeout time.Duration,
	allowInsecureTransport ...bool,
) (*Pool, error) {
	if len(allowInsecureTransport) > 1 {
		return nil, fmt.Errorf("%w: at most one insecure-transport policy may be supplied", errPoolConfiguration)
	}
	allowInsecure := len(allowInsecureTransport) == 1 && allowInsecureTransport[0]
	config, err := parsePoolConfig(databaseURL, allowInsecure)
	if err != nil {
		return nil, err
	}
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if err := admitWriter(ctx, conn); err != nil {
			if errors.Is(err, ErrBackupGateBusy) {
				return err
			}
			return fmt.Errorf("acquire PostgreSQL writer gate: %w", err)
		}
		return configureSession(ctx, conn.Exec, statementTimeout)
	}

	inner, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL pool: %w", err)
	}
	pool := &Pool{inner: inner, closeDone: make(chan struct{})}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping PostgreSQL pool: %w", err)
	}
	return pool, nil
}

func (p *Pool) Ping(ctx context.Context) error {
	return p.inner.Ping(ctx)
}

// Close closes the pool and waits for borrowed connections to be returned.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	p.startClose()
	<-p.closeDone
}

// CloseContext starts closing the pool and waits only until ctx expires.
// Borrowed connections are marked for destruction when they are returned.
func (p *Pool) CloseContext(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.startClose()
	select {
	case <-p.closeDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Pool) startClose() {
	p.closeOnce.Do(func() {
		p.coordinationMu.Lock()
		coordination := p.coordination
		p.coordinationClosed = true
		p.coordinationMu.Unlock()
		p.inner.Reset()
		if coordination != nil {
			coordination.Reset()
		}
		go func() {
			p.inner.Close()
			if coordination != nil {
				coordination.Close()
			}
			close(p.closeDone)
		}()
	})
}

func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	return p.inner.Acquire(ctx)
}

func (p *Pool) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	return p.inner.Exec(ctx, sql, arguments...)
}

func (p *Pool) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	return p.inner.Query(ctx, sql, arguments...)
}

func (p *Pool) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	return p.inner.QueryRow(ctx, sql, arguments...)
}

// Stats returns a complete point-in-time snapshot of the pgx pool counters and
// gauges. A nil pool has no connections and returns the zero snapshot.
func (p *Pool) Stats() PoolStats {
	if p == nil || p.inner == nil {
		return PoolStats{}
	}
	stats := p.inner.Stat()
	return PoolStats{
		AcquireCount:            stats.AcquireCount(),
		AcquireDuration:         stats.AcquireDuration(),
		AcquiredConns:           stats.AcquiredConns(),
		CanceledAcquireCount:    stats.CanceledAcquireCount(),
		ConstructingConns:       stats.ConstructingConns(),
		EmptyAcquireCount:       stats.EmptyAcquireCount(),
		EmptyAcquireWaitTime:    stats.EmptyAcquireWaitTime(),
		IdleConns:               stats.IdleConns(),
		MaxConns:                stats.MaxConns(),
		MaxIdleDestroyCount:     stats.MaxIdleDestroyCount(),
		MaxLifetimeDestroyCount: stats.MaxLifetimeDestroyCount(),
		NewConnsCount:           stats.NewConnsCount(),
		TotalConns:              stats.TotalConns(),
	}
}
