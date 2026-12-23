// Package app wires the inbox watcher, stability tracker, worker pool,
// processor, and telemetry together (PRD F1-F5, F16-F27, D3).
package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/health"
	"github.com/tedski/podcast-inbox-sorter/internal/inbox"
	"github.com/tedski/podcast-inbox-sorter/internal/mover"
	"github.com/tedski/podcast-inbox-sorter/internal/observability"
	"github.com/tedski/podcast-inbox-sorter/internal/process"
	"github.com/tedski/podcast-inbox-sorter/internal/tags"
)

// App is the running service core.
type App struct {
	Cfg     config.Config
	Log     *slog.Logger
	Inbox   *os.Root
	Outbox  *os.Root
	Proc    *process.Processor
	Metrics *observability.Metrics
	Tracer  trace.Tracer

	tracker *inbox.Tracker
}

var defaultTracer = noop.NewTracerProvider().Tracer(observability.ServiceName)

// New validates configuration and prepares roots, reserved directories, and
// the processor. Call Run to start watching, and Close when finished.
func New(cfg config.Config, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := cfg.ValidateIdentity(os.Geteuid(), os.Getegid()); err != nil {
		return nil, err
	}
	if err := cfg.ValidatePaths(); err != nil {
		return nil, err
	}
	inRoot, err := os.OpenRoot(cfg.InboxDir)
	if err != nil {
		return nil, err
	}
	outRoot, err := os.OpenRoot(cfg.OutboxDir)
	if err != nil {
		_ = inRoot.Close()
		return nil, err
	}
	a := &App{
		Cfg:     cfg,
		Log:     logger,
		Inbox:   inRoot,
		Outbox:  outRoot,
		Tracer:  defaultTracer,
		tracker: inbox.NewTracker(cfg.SettleTimeout),
	}
	a.Proc = process.New(cfg, inRoot, outRoot, tags.New())
	a.Proc.Tracer = a.Tracer
	if !cfg.DryRun {
		m := mover.New(cfg.FileMode, cfg.DirMode, cfg.TargetUID, cfg.TargetGID)
		for _, dir := range []string{inbox.FailedDir, inbox.ConflictsDir} {
			if err := m.EnsureDir(inRoot, dir); err != nil {
				_ = a.Close()
				return nil, err
			}
		}
	}
	return a, nil
}

// SetTelemetry attaches logger, metrics, and tracer from Telemetry.
func (a *App) SetTelemetry(tel *observability.Telemetry) {
	if tel == nil {
		return
	}
	if tel.Logger != nil {
		a.Log = tel.Logger
	}
	a.Metrics = tel.Metrics
	if tel.Tracer != nil {
		a.Tracer = tel.Tracer
		if a.Proc != nil {
			a.Proc.Tracer = tel.Tracer
		}
	}
}

// Close releases the root handles.
func (a *App) Close() error {
	var err error
	if a.Inbox != nil {
		err = a.Inbox.Close()
		a.Inbox = nil
	}
	if a.Outbox != nil {
		if cerr := a.Outbox.Close(); err == nil {
			err = cerr
		}
		a.Outbox = nil
	}
	return err
}

func (a *App) tracer() trace.Tracer {
	if a.Tracer != nil {
		return a.Tracer
	}
	return defaultTracer
}

type job struct {
	rel string
	ctx context.Context
	tr  *fileTrace
}

type completion struct {
	rel   string
	reset bool
}

type fileTrace struct {
	rootCtx     context.Context
	rootSpan    trace.Span
	detectCtx   context.Context
	detectSpan  trace.Span
	settleSpan  trace.Span
	settleEnded bool
}

// Run watches the inbox and processes files until ctx is canceled. It returns
// nil on graceful shutdown.
func (a *App) Run(ctx context.Context) error {
	w, err := inbox.NewWatcher(a.Cfg.InboxDir)
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()

	workers := a.Cfg.Workers
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan job, max(64, workers*8))
	done := make(chan completion, max(64, workers*8))
	scanReq := make(chan struct{}, 1)

	var workersWG sync.WaitGroup
	workersWG.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer workersWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case j, ok := <-jobs:
					if !ok {
						return
					}
					start := time.Now()
					res, perr := a.Proc.Process(j.ctx, j.rel)
					dur := time.Since(start)
					// End the trace before emitting the decision log so a visible
					// "moved" log line guarantees the trace spans are complete
					// (the span context remains available in ctx for trace_id).
					if j.tr != nil {
						a.finishTrace(j.tr, res, perr)
					}
					a.logResult(j.ctx, res, perr)
					a.recordMetrics(res, dur)
					reset := perr != nil && !errors.Is(perr, context.Canceled) && !errors.Is(perr, context.DeadlineExceeded)
					select {
					case done <- completion{rel: j.rel, reset: reset}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}

	var hbWG sync.WaitGroup
	if a.Cfg.HealthcheckFile != "" {
		hbWG.Add(1)
		go func() {
			defer hbWG.Done()
			a.heartbeatLoop(ctx)
		}()
	}

	triggerScan := func() {
		select {
		case scanReq <- struct{}{}:
		default:
		}
	}

	var rescanTimer *time.Timer
	var rescanC <-chan time.Time
	resetRescan := func() {
		if rescanTimer == nil {
			rescanTimer = time.NewTimer(a.Cfg.RescanInterval)
		} else {
			if !rescanTimer.Stop() {
				select {
				case <-rescanTimer.C:
				default:
				}
			}
			rescanTimer.Reset(a.Cfg.RescanInterval)
		}
		rescanC = rescanTimer.C
	}
	resetRescan()
	defer func() {
		if rescanTimer != nil {
			rescanTimer.Stop()
		}
	}()

	var settleTimer *time.Timer
	var settleC <-chan time.Time
	stopSettle := func() {
		if settleTimer != nil {
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
		}
		settleC = nil
	}
	resetSettle := func() {
		stopSettle()
		d, ok := a.tracker.NextCheck()
		if !ok || d <= 0 {
			return
		}
		if settleTimer == nil {
			settleTimer = time.NewTimer(d)
		} else {
			settleTimer.Reset(d)
		}
		settleC = settleTimer.C
	}
	defer stopSettle()

	inFlight := make(map[string]bool)
	traces := make(map[string]*fileTrace)
	settledLogged := make(map[string]bool)

	doScan := func() {
		seen := make(map[string]bool)
		scanErr := inbox.Scan(a.Inbox, func(e inbox.Entry) error {
			seen[e.RelPath] = true
			stable, first := a.tracker.Observe(e.RelPath, e.Size, e.ModTime)
			if first {
				tr := a.startTrace(ctx, e.RelPath, e.Size)
				traces[e.RelPath] = tr
				a.Log.InfoContext(tr.detectCtx, "detected",
					"event", "detected", "source", e.RelPath, "size_bytes", e.Size)
				if tr.detectSpan != nil {
					tr.detectSpan.End()
					tr.detectSpan = nil
				}
			}
			tr := traces[e.RelPath]
			logCtx := ctx
			if tr != nil {
				logCtx = tr.rootCtx
			}
			if stable && !settledLogged[e.RelPath] {
				settledLogged[e.RelPath] = true
				a.Log.InfoContext(logCtx, "settled", "event", "settled", "source", e.RelPath)
			}
			if !stable || inFlight[e.RelPath] {
				return nil
			}
			// The settle wait is complete once the file is stable; end it
			// before handing the trace to a worker.
			if tr != nil && !tr.settleEnded && tr.settleSpan != nil {
				tr.settleSpan.End()
				tr.settleEnded = true
				tr.settleSpan = nil
			}
			jobCtx := ctx
			if tr != nil {
				jobCtx = tr.rootCtx
			}
			select {
			case jobs <- job{rel: e.RelPath, ctx: jobCtx, tr: tr}:
				inFlight[e.RelPath] = true
			default:
				// Queue is full; try again on a later scan.
			}
			return nil
		})
		if scanErr != nil {
			a.Log.ErrorContext(ctx, "inbox scan failed", "event", "scan_error", "error", scanErr)
		}
		a.tracker.Prune(seen)
		for rel := range settledLogged {
			if !seen[rel] {
				delete(settledLogged, rel)
			}
		}
		for rel, tr := range traces {
			if !seen[rel] && !inFlight[rel] {
				a.endVanishedTrace(tr)
				delete(traces, rel)
			}
		}
		if a.Metrics != nil {
			a.Metrics.SetInboxWaiting(a.tracker.Len())
			a.Metrics.SetSettling(a.tracker.Settling())
			a.Metrics.SetOldestAge(a.tracker.OldestAge())
			if scanErr == nil {
				a.Metrics.MarkScan(time.Now())
			}
		}
		if err := w.SyncWatches(); err != nil {
			a.Log.WarnContext(ctx, "watcher sync failed", "error", err)
		}
		resetSettle()
		resetRescan()
	}

	// Initial scan (F2: pick up files present at startup).
	doScan()

	for {
		select {
		case <-ctx.Done():
			close(jobs)
			workersWG.Wait()
			hbWG.Wait()
			for _, tr := range traces {
				a.endVanishedTrace(tr)
			}
			return nil
		case ev := <-w.Events:
			if w.IsEventRelevant(ev.Name) {
				triggerScan()
			}
		case err := <-w.Errors:
			if err != nil {
				a.Log.WarnContext(ctx, "watcher error", "error", err)
			}
		case <-scanReq:
			doScan()
		case <-rescanC:
			doScan()
		case <-settleC:
			doScan()
		case c := <-done:
			delete(inFlight, c.rel)
			delete(traces, c.rel)
			if c.reset {
				a.tracker.Reset(c.rel)
				delete(settledLogged, c.rel)
				triggerScan()
			}
		}
	}
}

func (a *App) startTrace(ctx context.Context, rel string, size int64) *fileTrace {
	rootCtx, rootSpan := a.tracer().Start(ctx, "process_file",
		trace.WithAttributes(
			attribute.String("podcast.source_path", rel),
			attribute.Int64("file.size", size),
		))
	detectCtx, detectSpan := a.tracer().Start(rootCtx, "detect",
		trace.WithAttributes(attribute.String("podcast.source_path", rel)))
	_, settleSpan := a.tracer().Start(rootCtx, "settle_wait",
		trace.WithAttributes(
			attribute.String("podcast.source_path", rel),
			attribute.String("podcast.settle_window", a.Cfg.SettleTimeout.String()),
		))
	return &fileTrace{
		rootCtx:    rootCtx,
		rootSpan:   rootSpan,
		detectCtx:  detectCtx,
		detectSpan: detectSpan,
		settleSpan: settleSpan,
	}
}

func (a *App) endVanishedTrace(tr *fileTrace) {
	if tr == nil {
		return
	}
	if tr.detectSpan != nil {
		tr.detectSpan.End()
		tr.detectSpan = nil
	}
	if tr.settleSpan != nil && !tr.settleEnded {
		tr.settleSpan.End()
		tr.settleEnded = true
	}
	if tr.rootSpan != nil {
		tr.rootSpan.SetAttributes(attribute.String("podcast.outcome", "vanished"))
		tr.rootSpan.End()
	}
}

func (a *App) finishTrace(tr *fileTrace, res process.Result, err error) {
	if tr == nil {
		return
	}
	span := tr.rootSpan
	if span == nil {
		return
	}
	span.SetAttributes(
		attribute.String("podcast.source_path", res.Source),
		attribute.String("podcast.show_name", res.ShowName),
		attribute.String("podcast.episode_title", res.EpisodeTitle),
		attribute.String("podcast.outcome", string(res.Outcome)),
		attribute.String("podcast.destination_path", res.Destination),
		attribute.String("podcast.moved_to", res.MovedTo),
		attribute.String("podcast.reason", res.Reason),
		attribute.Int64("file.size", res.SourceSize),
		attribute.Int64("podcast.bytes", res.Bytes),
		attribute.Bool("podcast.dry_run", res.DryRun),
	)
	failed := res.Outcome == process.OutcomeFailed || res.Outcome == process.OutcomeWouldFail
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else if failed && res.Reason != "" {
		span.RecordError(errors.New(res.Reason))
		span.SetStatus(codes.Error, res.Reason)
	}
	span.End()
}

func (a *App) recordMetrics(res process.Result, dur time.Duration) {
	if res.DryRun || a.Metrics == nil {
		return
	}
	a.Metrics.RecordProcessed(string(res.Outcome))
	if res.Outcome == process.OutcomeMoved {
		a.Metrics.AddBytesMoved(res.Bytes)
	}
	a.Metrics.RecordDuration(dur)
}

func (a *App) logResult(ctx context.Context, res process.Result, err error) {
	attrs := []any{
		"event", string(res.Outcome),
		"outcome", string(res.Outcome),
		"source", res.Source,
		"destination", res.Destination,
		"moved_to", res.MovedTo,
		"reason", res.Reason,
		"bytes", res.Bytes,
		"dry_run", res.DryRun,
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
		a.Log.ErrorContext(ctx, string(res.Outcome), attrs...)
		return
	}
	if res.Outcome == process.OutcomeFailed {
		a.Log.ErrorContext(ctx, string(res.Outcome), attrs...)
		return
	}
	if res.Outcome == process.OutcomeWouldFail {
		a.Log.WarnContext(ctx, string(res.Outcome), attrs...)
		return
	}
	a.Log.InfoContext(ctx, string(res.Outcome), attrs...)
}

func (a *App) heartbeatLoop(ctx context.Context) {
	touch := func() {
		if err := health.Touch(a.Cfg.HealthcheckFile); err != nil {
			a.Log.WarnContext(ctx, "heartbeat write failed", "error", err)
			return
		}
		if a.Metrics != nil {
			a.Metrics.MarkHeartbeat(time.Now())
		}
	}
	touch()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			touch()
		}
	}
}
