package observability

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds the service's Prometheus collectors.
type Metrics struct {
	registry       *prometheus.Registry
	filesProcessed *prometheus.CounterVec
	procDuration   prometheus.Histogram
	inboxWaiting   prometheus.Gauge
	oldestAge      prometheus.Gauge
	settling       prometheus.Gauge
	bytesMoved     prometheus.Counter
	lastScan       prometheus.Gauge
	scanCycles     prometheus.Counter
	heartbeat      prometheus.Gauge
}

// NewMetrics registers all service metrics on a fresh registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		filesProcessed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "podcast_sorter_files_processed_total",
			Help: "Files processed by outcome.",
		}, []string{"outcome"}),
		procDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "podcast_sorter_processing_duration_seconds",
			Help:    "End-to-end processing time per file in seconds.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
		}),
		inboxWaiting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "podcast_sorter_inbox_files_waiting",
			Help: "Files currently waiting in the inbox.",
		}),
		oldestAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "podcast_sorter_inbox_oldest_file_age_seconds",
			Help: "Age in seconds of the oldest file waiting in the inbox.",
		}),
		settling: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "podcast_sorter_files_settling",
			Help: "Files currently inside the settle window.",
		}),
		bytesMoved: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "podcast_sorter_bytes_moved_total",
			Help: "Bytes moved into the Plex podcast tree.",
		}),
		lastScan: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "podcast_sorter_last_scan_timestamp_seconds",
			Help: "Unix timestamp of the last successful scan cycle.",
		}),
		scanCycles: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "podcast_sorter_scan_cycles_total",
			Help: "Total scan cycles completed.",
		}),
		heartbeat: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "podcast_sorter_health_heartbeat_timestamp_seconds",
			Help: "Unix timestamp of the last health heartbeat.",
		}),
	}
	reg.MustRegister(
		m.filesProcessed, m.procDuration, m.inboxWaiting, m.oldestAge,
		m.settling, m.bytesMoved, m.lastScan, m.scanCycles, m.heartbeat,
	)
	// Initialize outcome label series so they appear at zero.
	for _, outcome := range []string{"moved", "duplicate", "conflict", "failed"} {
		m.filesProcessed.WithLabelValues(outcome).Add(0)
	}
	return m
}

// Registry exposes the underlying registry for tests.
func (m *Metrics) Registry() *prometheus.Registry { return m.registry }

// Handler returns the Prometheus HTTP handler for /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// RecordProcessed increments the processed counter for a non-dry-run outcome.
func (m *Metrics) RecordProcessed(outcome string) {
	if m == nil {
		return
	}
	switch outcome {
	case "moved", "duplicate", "conflict", "failed":
		m.filesProcessed.WithLabelValues(outcome).Inc()
	}
}

// RecordDuration records end-to-end processing duration.
func (m *Metrics) RecordDuration(d time.Duration) {
	if m == nil {
		return
	}
	m.procDuration.Observe(d.Seconds())
}

// AddBytesMoved increments the bytes-moved counter.
func (m *Metrics) AddBytesMoved(n int64) {
	if m == nil || n <= 0 {
		return
	}
	m.bytesMoved.Add(float64(n))
}

// SetInboxWaiting updates the waiting-files gauge.
func (m *Metrics) SetInboxWaiting(n int) {
	if m == nil {
		return
	}
	m.inboxWaiting.Set(float64(n))
}

// SetOldestAge updates the oldest-waiting-file age gauge.
func (m *Metrics) SetOldestAge(d time.Duration) {
	if m == nil {
		return
	}
	m.oldestAge.Set(d.Seconds())
}

// SetSettling updates the settling-files gauge.
func (m *Metrics) SetSettling(n int) {
	if m == nil {
		return
	}
	m.settling.Set(float64(n))
}

// MarkScan updates the last-scan timestamp and scan counter.
func (m *Metrics) MarkScan(t time.Time) {
	if m == nil {
		return
	}
	m.lastScan.Set(float64(t.UnixNano()) / 1e9)
	m.scanCycles.Inc()
}

// MarkHeartbeat updates the heartbeat timestamp gauge.
func (m *Metrics) MarkHeartbeat(t time.Time) {
	if m == nil {
		return
	}
	m.heartbeat.Set(float64(t.UnixNano()) / 1e9)
}
