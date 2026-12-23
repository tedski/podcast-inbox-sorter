package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/health"
	"github.com/tedski/podcast-inbox-sorter/internal/observability"
)

type fakeCollector struct {
	collectortrace.UnimplementedTraceServiceServer
	mu   sync.Mutex
	reqs []*collectortrace.ExportTraceServiceRequest
}

func (c *fakeCollector) Export(ctx context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	c.mu.Unlock()
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

func (c *fakeCollector) snapshot() []*collectortrace.ExportTraceServiceRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*collectortrace.ExportTraceServiceRequest, len(c.reqs))
	copy(out, c.reqs)
	return out
}

func TestAppEmitsTraceLogsAndMetrics(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	collector := &fakeCollector{}
	srv := grpc.NewServer()
	collectortrace.RegisterTraceServiceServer(srv, collector)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	root := t.TempDir()
	inboxDir := filepath.Join(root, "inbox")
	outboxDir := filepath.Join(root, "outbox")
	if err := os.Mkdir(inboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"INBOX_DIR":                   inboxDir,
		"OUTBOX_DIR":                  outboxDir,
		"SETTLE_SECONDS":              "0.03",
		"RESCAN_SECONDS":              "0.05",
		"HEALTHCHECK_FILE":            filepath.Join(root, "heartbeat"),
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://" + lis.Addr().String(),
		"OTEL_EXPORTER_OTLP_INSECURE": "true",
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	logs := &safeBuffer{}
	tel, err := observability.New(cfg, logs)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	a, err := New(cfg, tel.Logger)
	if err != nil {
		t.Fatal(err)
	}
	a.SetTelemetry(tel)
	defer func() { _ = a.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = a.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Drop a tagged mp3 via a file write with the fixture content.
	data, err := os.ReadFile(filepath.Join("..", "tags", "testdata", "tagged.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inboxDir, "ep.mp3"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	want := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(outboxDir, filepath.FromSlash(want)))
		return err == nil && strings.Contains(logs.String(), `"event":"moved"`)
	}, "moved file and decision log")

	// Flush traces and verify span tree/attributes.
	fctx, fcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer fcancel()
	if err := tel.ForceFlush(fctx); err != nil {
		t.Fatalf("ForceFlush: %v", err)
	}
	spans := map[string]*tracepb.Span{}
	var rootSpan *tracepb.Span
	var traceID string
	for _, req := range collector.snapshot() {
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					spans[sp.Name] = sp
					if sp.Name == "process_file" {
						rootSpan = sp
						traceID = hex.EncodeToString(sp.TraceId)
					}
				}
			}
		}
	}
	if rootSpan == nil {
		t.Fatalf("no process_file span exported; got spans %v", keys(spans))
	}
	for _, name := range []string{"detect", "settle_wait", "extract_tags", "move"} {
		sp, ok := spans[name]
		if !ok {
			t.Errorf("missing span %q; have %v", name, keys(spans))
			continue
		}
		if hex.EncodeToString(sp.TraceId) != traceID {
			t.Errorf("span %q trace id mismatch", name)
		}
	}
	attrs := spanAttrs(rootSpan)
	if attrs["podcast.show_name"] != "Redemptive Love Study Course" {
		t.Errorf("show_name = %v", attrs["podcast.show_name"])
	}
	if attrs["podcast.outcome"] != "moved" {
		t.Errorf("outcome = %v", attrs["podcast.outcome"])
	}
	if attrs["file.size"] == nil {
		t.Error("file.size missing")
	}
	if attrs["podcast.destination_path"] != want {
		t.Errorf("destination_path = %v", attrs["podcast.destination_path"])
	}

	// Logs correlate to the trace via trace_id/span_id.
	var movedLine map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid log JSON %q: %v", line, err)
		}
		if m["event"] == "moved" {
			movedLine = m
		}
	}
	if movedLine == nil {
		t.Fatalf("no moved log line in %s", logs.String())
	}
	if movedLine["trace_id"] != traceID {
		t.Errorf("log trace_id = %v, want %s", movedLine["trace_id"], traceID)
	}
	if movedLine["span_id"] != hex.EncodeToString(rootSpan.SpanId) {
		t.Errorf("log span_id = %v, want root span id %s", movedLine["span_id"], hex.EncodeToString(rootSpan.SpanId))
	}

	// Metrics reflect the move.
	rec := httptestScrape(tel.Metrics)
	for _, want := range []string{
		`podcast_sorter_files_processed_total{outcome="moved"} 1`,
		`podcast_sorter_bytes_moved_total `,
	} {
		if !strings.Contains(rec, want) {
			t.Errorf("metrics missing %q\n%s", want, rec)
		}
	}
}

func TestAppProcessesWithUnreachableTelemetry(t *testing.T) {
	root := t.TempDir()
	inboxDir := filepath.Join(root, "inbox")
	outboxDir := filepath.Join(root, "outbox")
	if err := os.Mkdir(inboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"INBOX_DIR":                   inboxDir,
		"OUTBOX_DIR":                  outboxDir,
		"SETTLE_SECONDS":              "0.03",
		"RESCAN_SECONDS":              "0.05",
		"HEALTHCHECK_FILE":            filepath.Join(root, "heartbeat"),
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:1",
		"OTEL_EXPORTER_OTLP_INSECURE": "true",
		"OTEL_BSP_MAX_QUEUE_SIZE":     "2",
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	logs := &safeBuffer{}
	tel, err := observability.New(cfg, logs)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, tel.Logger)
	if err != nil {
		t.Fatal(err)
	}
	a.SetTelemetry(tel)
	defer func() { _ = a.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = a.Run(ctx)
		close(done)
	}()
	data, err := os.ReadFile(filepath.Join("..", "tags", "testdata", "tagged.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inboxDir, "ep.mp3"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	want := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(outboxDir, filepath.FromSlash(want)))
		return err == nil
	}, "moved file with unreachable telemetry")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("app did not stop with unreachable telemetry")
	}
	shutdownCtx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer scancel()
	_ = tel.Shutdown(shutdownCtx)
}

func TestAppWritesHeartbeat(t *testing.T) {
	a := startApp(t, nil)
	hbPath := filepath.Join(a.root, "heartbeat")
	waitFor(t, 2*time.Second, func() bool {
		_, err := os.Stat(hbPath)
		return err == nil
	}, "heartbeat file")
	if err := health.Check(hbPath, health.MaxAge(a.cfg.RescanInterval), time.Now()); err != nil {
		t.Fatalf("heartbeat check failed: %v", err)
	}
}

func httptestScrape(m *observability.Metrics) string {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	return rec.Body.String()
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func spanAttrs(sp *tracepb.Span) map[string]any {
	out := map[string]any{}
	for _, kv := range sp.Attributes {
		if kv.Value == nil {
			continue
		}
		switch v := kv.Value.Value.(type) {
		case *commonpb.AnyValue_StringValue:
			out[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			out[kv.Key] = v.IntValue
		case *commonpb.AnyValue_BoolValue:
			out[kv.Key] = v.BoolValue
		}
	}
	return out
}
