package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestLoggerTraceAndSpanIDs(t *testing.T) {
	cfg, err := config.Load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuffer{}
	logger := NewLogger(cfg, buf)

	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	tracer := tp.Tracer("test")
	ctx, span := tracer.Start(context.Background(), "test_span")
	logger.InfoContext(ctx, "hello", "event", "test")
	span.End()

	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.b.Bytes()), &line); err != nil {
		t.Fatalf("invalid JSON log: %v (%s)", err, buf.String())
	}
	sc := span.SpanContext()
	if line["trace_id"] != sc.TraceID().String() {
		t.Errorf("trace_id = %v, want %v", line["trace_id"], sc.TraceID().String())
	}
	if line["span_id"] != sc.SpanID().String() {
		t.Errorf("span_id = %v, want %v", line["span_id"], sc.SpanID().String())
	}
	if line["event"] != "test" {
		t.Errorf("event = %v", line["event"])
	}
}

func TestLoggerTextAndLevels(t *testing.T) {
	cfg, err := config.Load(func(k string) string {
		if k == "LOG_FORMAT" {
			return "text"
		}
		if k == "LOG_LEVEL" {
			return "warn"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuffer{}
	logger := NewLogger(cfg, buf)
	logger.Info("hidden")
	logger.Warn("shown")
	out := buf.String()
	if strings.Contains(out, "hidden") {
		t.Errorf("info log emitted at warn level: %q", out)
	}
	if !strings.Contains(out, "shown") {
		t.Errorf("warn log missing: %q", out)
	}
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Errorf("text format produced JSON: %q", out)
	}
}

func TestMetricsExposeRequiredSeries(t *testing.T) {
	m := NewMetrics()
	m.RecordProcessed("moved")
	m.RecordProcessed("duplicate")
	m.RecordProcessed("conflict")
	m.RecordProcessed("failed")
	m.RecordDuration(1500 * time.Millisecond)
	m.SetInboxWaiting(3)
	m.SetOldestAge(42 * time.Second)
	m.SetSettling(2)
	m.AddBytesMoved(1234)
	m.MarkScan(time.Date(2024, 5, 6, 12, 0, 0, 0, time.UTC))
	m.MarkHeartbeat(time.Date(2024, 5, 6, 12, 0, 1, 0, time.UTC))

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"podcast_sorter_files_processed_total{outcome=\"moved\"} 1",
		"podcast_sorter_files_processed_total{outcome=\"duplicate\"} 1",
		"podcast_sorter_files_processed_total{outcome=\"conflict\"} 1",
		"podcast_sorter_files_processed_total{outcome=\"failed\"} 1",
		"podcast_sorter_processing_duration_seconds_count 1",
		"podcast_sorter_inbox_files_waiting 3",
		"podcast_sorter_inbox_oldest_file_age_seconds 42",
		"podcast_sorter_files_settling 2",
		"podcast_sorter_bytes_moved_total 1234",
		"podcast_sorter_last_scan_timestamp_seconds 1.7149968e+09",
		"podcast_sorter_scan_cycles_total 1",
		"podcast_sorter_health_heartbeat_timestamp_seconds 1.714996801e+09",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\n%s", want, body)
		}
	}
}

func TestRateLimitedHandler(t *testing.T) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, nil))
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	h := &rateLimitedHandler{
		logger:   logger,
		interval: time.Minute,
		now:      func() time.Time { return now },
	}
	for i := 0; i < 5; i++ {
		h.Handle(errorsForTest("boom"))
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d log lines for burst, want 1: %s", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], "boom") {
		t.Errorf("log line missing error: %s", lines[0])
	}
	now = now.Add(time.Minute)
	h.Handle(errorsForTest("later"))
	lines = strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d log lines after interval, want 2", len(lines))
	}
	if !strings.Contains(lines[1], "suppressed") {
		t.Errorf("expected suppressed count in line: %s", lines[1])
	}
}

type errorsForTest string

func (e errorsForTest) Error() string { return string(e) }

func TestTelemetryDisabledWithoutEndpoint(t *testing.T) {
	cfg, err := config.Load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	tel, err := New(cfg, &syncBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	if tel.Metrics == nil || tel.Tracer == nil || tel.Logger == nil {
		t.Fatal("telemetry components missing")
	}
	// No valid span should be produced with no endpoint (noop tracer).
	_, span := tel.Tracer.Start(context.Background(), "noop")
	if span.SpanContext().IsValid() {
		t.Error("expected noop tracer when endpoint is empty")
	}
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = trace.SpanFromContext(context.Background())
}
