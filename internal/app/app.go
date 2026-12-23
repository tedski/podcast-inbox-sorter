// Package app wires the inbox watcher, stability tracker, worker pool, and
// processor together (PRD F1-F5, F16-F20, F23, D3).
package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/inbox"
	"github.com/tedski/podcast-inbox-sorter/internal/mover"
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
	tracker *inbox.Tracker
}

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
		tracker: inbox.NewTracker(cfg.SettleTimeout),
	}
	a.Proc = process.New(cfg, inRoot, outRoot, tags.New())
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

type completion struct {
	rel   string
	reset bool
}

// Run watches the inbox and processes files until ctx is canceled. It returns
// nil on graceful shutdown.
func (a *App) Run(ctx context.Context) error {
	w, err := inbox.NewWatcher(a.Cfg.InboxDir)
	if err != nil {
		return err
	}
	defer w.Close()

	workers := a.Cfg.Workers
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan string, max(64, workers*8))
	done := make(chan completion, max(64, workers*8))
	scanReq := make(chan struct{}, 1)

	// Worker pool.
	var workersWG sync.WaitGroup
	workersWG.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer workersWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case rel, ok := <-jobs:
					if !ok {
						return
					}
					res, perr := a.Proc.Process(ctx, rel)
					a.logResult(res, perr)
					reset := perr != nil && !errors.Is(perr, context.Canceled) && !errors.Is(perr, context.DeadlineExceeded)
					select {
					case done <- completion{rel: rel, reset: reset}:
					case <-ctx.Done():
						return
					}
				}
			}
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
	settledLogged := make(map[string]bool)

	doScan := func() {
		seen := make(map[string]bool)
		err := inbox.Scan(a.Inbox, func(e inbox.Entry) error {
			seen[e.RelPath] = true
			stable, first := a.tracker.Observe(e.RelPath, e.Size, e.ModTime)
			if first {
				a.Log.Info("detected", "event", "detected", "source", e.RelPath, "size_bytes", e.Size)
			}
			if stable && !settledLogged[e.RelPath] {
				settledLogged[e.RelPath] = true
				a.Log.Info("settled", "event", "settled", "source", e.RelPath)
			}
			if !stable || inFlight[e.RelPath] {
				return nil
			}
			select {
			case jobs <- e.RelPath:
				inFlight[e.RelPath] = true
			default:
				// Queue is full; try again on a later scan.
			}
			return nil
		})
		if err != nil {
			a.Log.Error("inbox scan failed", "event", "scan_error", "error", err)
		}
		a.tracker.Prune(seen)
		for rel := range settledLogged {
			if !seen[rel] {
				delete(settledLogged, rel)
			}
		}
		if err := w.SyncWatches(); err != nil {
			a.Log.Warn("watcher sync failed", "error", err)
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
			return nil
		case ev := <-w.Events:
			if w.IsEventRelevant(ev.Name) {
				triggerScan()
			}
		case err := <-w.Errors:
			if err != nil {
				a.Log.Warn("watcher error", "error", err)
			}
		case <-scanReq:
			doScan()
		case <-rescanC:
			doScan()
		case <-settleC:
			doScan()
		case c := <-done:
			delete(inFlight, c.rel)
			if c.reset {
				a.tracker.Reset(c.rel)
				delete(settledLogged, c.rel)
				// Re-scan soon so a reset file settles and is retried.
				triggerScan()
			}
		}
	}
}

func (a *App) logResult(res process.Result, err error) {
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
		a.Log.Error(string(res.Outcome), attrs...)
		return
	}
	if res.Outcome == process.OutcomeFailed {
		a.Log.Error(string(res.Outcome), attrs...)
		return
	}
	a.Log.Info(string(res.Outcome), attrs...)
}
