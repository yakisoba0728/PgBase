package observability

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const requestEntrySelect = `SELECT id,occurred_at,method,route,status,duration_ms,coalesce(host(client_ip),''),coalesce(auth_kind,''),coalesce(auth_id::text,'') FROM pgbase_meta.request_logs`

func scanRequestEntry(row pgx.Row) (RequestEntry, error) {
	var e RequestEntry
	err := row.Scan(&e.ID, &e.At, &e.Method, &e.Route, &e.Status, &e.DurationMS, &e.ClientIP, &e.AuthKind, &e.AuthID)
	return e, err
}

func (f RequestFilter) pageSize() int {
	if f.Limit <= 0 || f.Limit > 100 {
		return 50
	}
	return f.Limit
}

// Use one matching entry of lookahead. A page with exactly limit matches
// has no continuation unless another matching entry follows it.
func (p *RequestPage) add(e RequestEntry, limit int) bool {
	if len(p.Items) == limit {
		p.NextBefore = p.Items[limit-1].ID
		return false
	}
	p.Items = append(p.Items, e)
	return true
}

// Call with mu held. The initial lower bound is 1, even on an empty ring.
func (l *RequestLog) oldestRecentID() uint64 {
	if l.sequence > recentRequestCapacity {
		return l.sequence - recentRequestCapacity + 1
	}
	return 1
}

func (l *RequestLog) Search(ctx context.Context, f RequestFilter) (RequestPage, error) {
	if l.pool == nil {
		return l.searchRecent(f), nil
	}
	limit := f.pageSize()
	method, route := strings.ToUpper(strings.TrimSpace(f.Method)), strings.TrimSpace(f.Route)
	rows, err := l.pool.Query(ctx, requestEntrySelect+` WHERE ($1::bigint=0 OR id<$1) AND ($2::integer=0 OR status/100=$2) AND ($3='' OR method=$3) AND ($4='' OR route=$4) AND ($5::timestamptz IS NULL OR occurred_at >= $5) AND ($6::timestamptz IS NULL OR occurred_at < $6) AND ($8='' OR search_text LIKE $8 ESCAPE '\') ORDER BY id DESC LIMIT $7`, f.Before, f.StatusClass, method, route, f.From, f.To, limit+1, requestSearchPattern(f.Query))
	if err != nil {
		return RequestPage{}, err
	}
	defer rows.Close()
	p := RequestPage{Items: make([]RequestEntry, 0, limit)}
	for rows.Next() {
		e, err := scanRequestEntry(rows)
		if err != nil {
			return p, err
		}
		if !p.add(e, limit) {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	rows.Close()
	if err := l.pool.QueryRow(ctx, `SELECT COALESCE(min(id),0) FROM pgbase_meta.request_logs`).Scan(&p.OldestID); err != nil {
		return RequestPage{}, err
	}
	return p, nil
}

func (l *RequestLog) searchRecent(f RequestFilter) RequestPage {
	l.mu.RLock()
	defer l.mu.RUnlock()
	limit := f.pageSize()
	p := RequestPage{Items: make([]RequestEntry, 0, limit)}
	if l.sequence == 0 {
		return p
	}
	oldest := l.oldestRecentID()
	p.OldestID = oldest
	query := strings.ToLower(f.Query)
	for id := l.sequence; id >= oldest; id-- {
		if f.Before != 0 && id >= f.Before {
			continue
		}
		e := l.entries[(id-1)%recentRequestCapacity]
		if f.StatusClass != 0 && e.Status/100 != f.StatusClass {
			continue
		}
		if f.Method != "" && !strings.EqualFold(e.Method, f.Method) {
			continue
		}
		if f.Route != "" && e.Route != f.Route {
			continue
		}
		if f.From != nil && e.At.Before(*f.From) {
			continue
		}
		if f.To != nil && !e.At.Before(*f.To) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(strings.Join([]string{e.Route, e.ClientIP, e.AuthKind, e.AuthID}, " ")), query) {
			continue
		}
		if !p.add(e, limit) {
			break
		}
	}
	return p
}

func (l *RequestLog) Detail(ctx context.Context, id uint64) (RequestEntry, error) {
	if l.pool == nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
		if id < l.oldestRecentID() || id > l.sequence {
			return RequestEntry{}, ErrRequestLogNotFound
		}
		e := l.entries[(id-1)%recentRequestCapacity]
		if e.ID != id {
			return RequestEntry{}, ErrRequestLogNotFound
		}
		return e, nil
	}
	e, err := scanRequestEntry(l.pool.QueryRow(ctx, requestEntrySelect+` WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return RequestEntry{}, ErrRequestLogNotFound
	}
	if err != nil {
		return RequestEntry{}, fmt.Errorf("read request log entry %d: %w", id, err)
	}
	return e, nil
}

// Statistics covers [from, to); nil bounds are open.
func (l *RequestLog) Statistics(ctx context.Context, from, to *time.Time) (RequestStatistics, error) {
	s := RequestStatistics{Dropped: l.Dropped(), StatusClasses: map[string]uint64{}}
	if l.pool == nil {
		l.recentStatistics(&s, from, to)
		return s, nil
	}
	// Bounds are added only when present so the occurred_at index stays usable
	// under a cached generic plan.
	where, args := "", []any{}
	for _, bound := range []struct {
		value *time.Time
		op    string
	}{{from, ">="}, {to, "<"}} {
		if bound.value != nil {
			args = append(args, *bound.value)
			where += fmt.Sprintf(" AND occurred_at %s $%d", bound.op, len(args))
		}
	}
	if where != "" {
		where = " WHERE true" + where
	}
	var avg *float64
	if err := l.pool.QueryRow(ctx, `SELECT count(*),min(occurred_at),max(occurred_at),avg(duration_ms) FROM pgbase_meta.request_logs`+where, args...).Scan(&s.Total, &s.OldestAt, &s.NewestAt, &avg); err != nil {
		return s, err
	}
	if avg != nil {
		s.AverageDurationMS = *avg
	}
	rows, err := l.pool.Query(ctx, `SELECT status/100,count(*) FROM pgbase_meta.request_logs`+where+` GROUP BY status/100 ORDER BY status/100`, args...)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var c int
		var n uint64
		if err := rows.Scan(&c, &n); err != nil {
			return s, err
		}
		s.StatusClasses[fmt.Sprintf("%dxx", c)] = n
	}
	return s, rows.Err()
}

// Escape LIKE metacharacters so searches remain literal substrings.
func requestSearchPattern(query string) string {
	if query == "" {
		return ""
	}
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(query)) + "%"
}

func (l *RequestLog) recentStatistics(s *RequestStatistics, from, to *time.Time) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for id := l.oldestRecentID(); id <= l.sequence; id++ {
		e := l.entries[(id-1)%recentRequestCapacity]
		if (from != nil && e.At.Before(*from)) || (to != nil && !e.At.Before(*to)) {
			continue
		}
		s.Total++
		s.StatusClasses[fmt.Sprintf("%dxx", e.Status/100)]++
		if s.OldestAt == nil || e.At.Before(*s.OldestAt) {
			at := e.At
			s.OldestAt = &at
		}
		if s.NewestAt == nil || e.At.After(*s.NewestAt) {
			at := e.At
			s.NewestAt = &at
		}
		s.AverageDurationMS += float64(e.DurationMS)
	}
	if s.Total > 0 {
		s.AverageDurationMS /= float64(s.Total)
	}
}
