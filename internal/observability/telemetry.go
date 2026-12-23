// Package observability implements structured logging with trace/span IDs,
// Prometheus metrics, and OTLP trace export with bounded, non-blocking
// telemetry (PRD F21-F27).
package observability

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
)

// ServiceName is the OpenTelemetry service.name resource attribute.
const ServiceName = "podcast-inbox-sorter"

// Version is set at build time via -ldflags.
var Version = "dev"

// Telemetry bundles logger, metrics, and tracer provider for the service.
type Telemetry struct {
	Logger  *slog.Logger
	Metrics *Metrics
	Tracer  trace.Tracer
	tp      *sdktrace.TracerProvider
}

// New constructs telemetry from config. Trace export is disabled when
// OTEL_EXPORTER_OTLP_ENDPOINT is empty. Export failures are handled in a
// bounded, non-blocking way and never affect file processing.
func New(cfg config.Config, out io.Writer) (*Telemetry, error) {
	logger := NewLogger(cfg, out)
	metrics := NewMetrics()
	t := &Telemetry{Logger: logger, Metrics: metrics}
	if strings.TrimSpace(cfg.OTelEndpoint) == "" {
		t.Tracer = noop.NewTracerProvider().Tracer(ServiceName)
		return t, nil
	}

	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpointURL(cfg.OTelEndpoint),
		otlptracegrpc.WithTimeout(2 * time.Second),
		otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}),
	}
	if cfg.OTelInsecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	exp, err := otlptracegrpc.New(context.Background(), opts...)
	if err != nil {
		return nil, err
	}
	res := resource.NewWithAttributes(
		"",
		attribute.String("service.name", ServiceName),
		attribute.String("service.version", Version),
	)
	queueSize := cfg.OTelBSPMaxQueue
	if queueSize < 1 {
		queueSize = 2048
	}
	batchSize := 512
	if queueSize < batchSize {
		batchSize = queueSize
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(parseSampler(cfg.OTelSampler)),
		sdktrace.WithBatcher(exp,
			sdktrace.WithMaxQueueSize(queueSize),
			sdktrace.WithMaxExportBatchSize(batchSize),
			sdktrace.WithExportTimeout(2*time.Second),
			sdktrace.WithBatchTimeout(2*time.Second),
		),
	)
	otel.SetErrorHandler(&rateLimitedHandler{logger: logger, interval: time.Minute})
	t.tp = tp
	t.Tracer = tp.Tracer(ServiceName)
	return t, nil
}

// Shutdown flushes pending spans with the supplied context.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil || t.tp == nil {
		return nil
	}
	if err := t.tp.Shutdown(ctx); err != nil {
		return err
	}
	return nil
}

// ForceFlush flushes pending spans.
func (t *Telemetry) ForceFlush(ctx context.Context) error {
	if t == nil || t.tp == nil {
		return nil
	}
	return t.tp.ForceFlush(ctx)
}

func parseSampler(name string) sdktrace.Sampler {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	case "parentbased_always_on", "":
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	default:
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	}
}

// rateLimitedHandler logs telemetry errors at most once per interval and
// reports how many errors were suppressed.
type rateLimitedHandler struct {
	mu         sync.Mutex
	logger     *slog.Logger
	interval   time.Duration
	now        func() time.Time
	last       time.Time
	suppressed int
}

func (h *rateLimitedHandler) Handle(err error) {
	if err == nil {
		return
	}
	nowFn := h.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	h.mu.Lock()
	if !h.last.IsZero() && now.Sub(h.last) < h.interval {
		h.suppressed++
		h.mu.Unlock()
		return
	}
	suppressed := h.suppressed
	h.suppressed = 0
	h.last = now
	h.mu.Unlock()
	attrs := []any{"error", err.Error()}
	if suppressed > 0 {
		attrs = append(attrs, "suppressed", suppressed)
	}
	if h.logger != nil {
		h.logger.Warn("telemetry export error (rate limited)", attrs...)
	}
}

// IsUnreachableTelemetry reports whether err looks like a connection failure
// (used in tests and diagnostics).
func IsUnreachableTelemetry(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connect:") ||
		strings.Contains(msg, "unavailable")
}
