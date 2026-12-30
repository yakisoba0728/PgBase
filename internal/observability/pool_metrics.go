package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/yakisoba0728/PgBase/internal/database"
)

type poolCollector struct {
	stats   func() database.PoolStats
	metrics []poolMetric
}

// Keep each descriptor, value type and field together. Describe and Collect
// iterate the same definitions and each scrape takes one pool snapshot.
type poolMetric struct {
	desc  *prometheus.Desc
	kind  prometheus.ValueType
	value func(*database.PoolStats) float64
}

func newPoolCollector(stats func() database.PoolStats) *poolCollector {
	if stats == nil {
		stats = func() database.PoolStats { return database.PoolStats{} }
	}
	metric := func(name, help string, kind prometheus.ValueType, value func(*database.PoolStats) float64) poolMetric {
		desc := prometheus.NewDesc(prometheus.BuildFQName("pgbase", "database_pool", name), help, nil, nil)
		return poolMetric{desc: desc, kind: kind, value: value}
	}
	return &poolCollector{stats: stats, metrics: []poolMetric{
		metric("acquire_count_total", "Total successful connection acquisitions.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.AcquireCount) }),
		metric("acquire_duration_seconds_total", "Cumulative duration of successful connection acquisitions in seconds.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return s.AcquireDuration.Seconds() }),
		metric("acquired_connections", "Current number of acquired connections.", prometheus.GaugeValue,
			func(s *database.PoolStats) float64 { return float64(s.AcquiredConns) }),
		metric("canceled_acquire_count_total", "Total connection acquisitions canceled by context.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.CanceledAcquireCount) }),
		metric("constructing_connections", "Current number of connections being constructed.", prometheus.GaugeValue,
			func(s *database.PoolStats) float64 { return float64(s.ConstructingConns) }),
		metric("empty_acquire_count_total", "Total acquisitions that waited because the pool was empty.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.EmptyAcquireCount) }),
		metric("empty_acquire_wait_seconds_total", "Cumulative time waiting because the pool was empty in seconds.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return s.EmptyAcquireWaitTime.Seconds() }),
		metric("idle_connections", "Current number of idle connections.", prometheus.GaugeValue,
			func(s *database.PoolStats) float64 { return float64(s.IdleConns) }),
		metric("max_connections", "Configured maximum pool connections.", prometheus.GaugeValue,
			func(s *database.PoolStats) float64 { return float64(s.MaxConns) }),
		metric("max_idle_destroy_count_total", "Total connections destroyed after exceeding maximum idle time.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.MaxIdleDestroyCount) }),
		metric("max_lifetime_destroy_count_total", "Total connections destroyed after exceeding maximum lifetime.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.MaxLifetimeDestroyCount) }),
		metric("new_connections_count_total", "Total connections constructed by the pool.", prometheus.CounterValue,
			func(s *database.PoolStats) float64 { return float64(s.NewConnsCount) }),
		metric("total_connections", "Current total pool connections.", prometheus.GaugeValue,
			func(s *database.PoolStats) float64 { return float64(s.TotalConns) }),
	}}
}

func (c *poolCollector) Describe(descriptions chan<- *prometheus.Desc) {
	for _, metric := range c.metrics {
		descriptions <- metric.desc
	}
}

func (c *poolCollector) Collect(metrics chan<- prometheus.Metric) {
	stats := c.stats()
	for _, metric := range c.metrics {
		metrics <- prometheus.MustNewConstMetric(metric.desc, metric.kind, metric.value(&stats))
	}
}
