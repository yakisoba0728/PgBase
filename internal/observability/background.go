package observability

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// BackgroundState is the durable state of background work, read from the
// database when /metrics is scraped. Nil fields are unknown and not exposed.
type BackgroundState struct {
	// RealtimePending and RealtimeDead count undelivered outbox events that
	// are waiting for delivery or have stopped retrying.
	RealtimePending int64
	RealtimeDead    int64
	// RealtimeOldestPending is when the oldest pending event was enqueued.
	RealtimeOldestPending *time.Time
	// JobsFailing counts enabled scheduled jobs whose latest run failed.
	JobsFailing int64
	// BackupLastSuccess is when the newest retained backup archive was
	// published. Nil when no archive has been published.
	BackupLastSuccess *time.Time
}

// BackgroundSampler reads BackgroundState. It must be cheap: it runs at most
// once per backgroundSampleTTL and under backgroundSampleTimeout.
type BackgroundSampler func(context.Context) (BackgroundState, error)

const (
	backgroundSampleTTL     = 15 * time.Second
	backgroundSampleTimeout = 2 * time.Second
)

// backgroundCollector exposes BackgroundState as gauges. Scrapes share one
// cached sample per TTL, so a scrape storm cannot multiply database load. A
// failed sample exposes no background gauges until the next successful one,
// rather than stale values; alert on their absence.
type backgroundCollector struct {
	now func() time.Time

	mu       sync.Mutex
	sample   BackgroundSampler
	cached   BackgroundState
	cachedOK bool
	cachedAt time.Time

	pending       *prometheus.Desc
	dead          *prometheus.Desc
	oldestPending *prometheus.Desc
	jobsFailing   *prometheus.Desc
	backupSuccess *prometheus.Desc
}

func newBackgroundCollector() *backgroundCollector {
	return &backgroundCollector{
		now:           time.Now,
		pending:       prometheus.NewDesc("pgbase_realtime_outbox_pending", "Record mutation events waiting for realtime delivery.", nil, nil),
		dead:          prometheus.NewDesc("pgbase_realtime_outbox_dead", "Record mutation events whose realtime delivery stopped retrying (dead letters).", nil, nil),
		oldestPending: prometheus.NewDesc("pgbase_realtime_outbox_oldest_pending_age_seconds", "Age of the oldest pending realtime delivery in seconds; 0 when none is pending.", nil, nil),
		jobsFailing:   prometheus.NewDesc("pgbase_jobs_failing", "Enabled scheduled jobs whose most recent run failed.", nil, nil),
		backupSuccess: prometheus.NewDesc("pgbase_backup_last_success_timestamp_seconds", "Unix time the newest retained backup archive was published.", nil, nil),
	}
}

// SetBackgroundSampler installs the database reader behind the background
// gauges. Without one, the gauges are not exposed.
func (m *Metrics) SetBackgroundSampler(sample BackgroundSampler) {
	if m == nil {
		return
	}
	m.background.mu.Lock()
	defer m.background.mu.Unlock()
	m.background.sample = sample
	m.background.cachedOK = false
	m.background.cachedAt = time.Time{}
}

func (c *backgroundCollector) Describe(descriptions chan<- *prometheus.Desc) {
	descriptions <- c.pending
	descriptions <- c.dead
	descriptions <- c.oldestPending
	descriptions <- c.jobsFailing
	descriptions <- c.backupSuccess
}

func (c *backgroundCollector) Collect(metrics chan<- prometheus.Metric) {
	state, ok := c.current()
	if !ok {
		return
	}
	now := c.now()
	oldest := 0.0
	if state.RealtimeOldestPending != nil {
		oldest = max(0, now.Sub(*state.RealtimeOldestPending).Seconds())
	}
	metrics <- prometheus.MustNewConstMetric(c.pending, prometheus.GaugeValue, float64(state.RealtimePending))
	metrics <- prometheus.MustNewConstMetric(c.dead, prometheus.GaugeValue, float64(state.RealtimeDead))
	metrics <- prometheus.MustNewConstMetric(c.oldestPending, prometheus.GaugeValue, oldest)
	metrics <- prometheus.MustNewConstMetric(c.jobsFailing, prometheus.GaugeValue, float64(state.JobsFailing))
	if state.BackupLastSuccess != nil {
		metrics <- prometheus.MustNewConstMetric(c.backupSuccess, prometheus.GaugeValue, float64(state.BackupLastSuccess.UnixNano())/1e9)
	}
}

func (c *backgroundCollector) current() (BackgroundState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sample == nil {
		return BackgroundState{}, false
	}
	now := c.now()
	if !c.cachedAt.IsZero() && now.Sub(c.cachedAt) < backgroundSampleTTL {
		return c.cached, c.cachedOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), backgroundSampleTimeout)
	defer cancel()
	state, err := c.sample(ctx)
	c.cached, c.cachedOK, c.cachedAt = state, err == nil, now
	return c.cached, c.cachedOK
}
