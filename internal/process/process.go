// Package process orchestrates per-file handling: tag extraction, destination
// resolution, collision/duplicate decisions, failure quarantine, and cleanup
// (PRD F16-F20, F23).
package process

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/fields"
	"github.com/tedski/podcast-inbox-sorter/internal/inbox"
	"github.com/tedski/podcast-inbox-sorter/internal/mover"
	"github.com/tedski/podcast-inbox-sorter/internal/tags"
	"github.com/tedski/podcast-inbox-sorter/internal/template"
)

// Outcome is the decision made for a file.
type Outcome string

const (
	OutcomeMoved     Outcome = "moved"
	OutcomeDuplicate Outcome = "duplicate"
	OutcomeConflict  Outcome = "conflict"
	OutcomeFailed    Outcome = "failed"

	OutcomeWouldMove      Outcome = "would_move"
	OutcomeWouldDuplicate Outcome = "would_duplicate"
	OutcomeWouldConflict  Outcome = "would_conflict"
	OutcomeWouldFail      Outcome = "would_fail"
)

// Result describes the outcome of processing one file.
type Result struct {
	Outcome      Outcome
	Source       string // relative to inbox
	Destination  string // intended destination relative to outbox
	MovedTo      string // actual path for conflict/failed; same as Destination when moved
	Reason       string
	Bytes        int64
	SourceSize   int64
	ShowName     string
	EpisodeTitle string
	DryRun       bool
}

// Processor handles files in one inbox/outbox pair.
type Processor struct {
	Cfg    config.Config
	Tags   tags.Reader
	Mover  *mover.Mover
	Inbox  *os.Root
	Outbox *os.Root
	Now    func() time.Time
	Tracer trace.Tracer
}

var noopTracer = noop.NewTracerProvider().Tracer("podcast-inbox-sorter")

func (p *Processor) tracer() trace.Tracer {
	if p.Tracer != nil {
		return p.Tracer
	}
	return noopTracer
}

// New creates a Processor.
func New(cfg config.Config, inboxRoot, outboxRoot *os.Root, tagReader tags.Reader) *Processor {
	if tagReader == nil {
		tagReader = tags.New()
	}
	if cfg.ParsedTemplate == nil {
		if t, err := template.Parse(cfg.DestTemplate, cfg.MaxComponentLength); err == nil {
			cfg.ParsedTemplate = t
		}
	}
	return &Processor{
		Cfg:    cfg,
		Tags:   tagReader,
		Mover:  mover.New(cfg.FileMode, cfg.DirMode, cfg.TargetUID, cfg.TargetGID),
		Inbox:  inboxRoot,
		Outbox: outboxRoot,
		Now:    time.Now,
	}
}

func (p *Processor) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Process handles relPath (slash-separated relative to INBOX_DIR).
func (p *Processor) Process(ctx context.Context, relPath string) (res Result, retErr error) {
	relPath = filepath.ToSlash(filepath.Clean(relPath))
	res = Result{Source: relPath, DryRun: p.Cfg.DryRun}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if !filepath.IsLocal(filepath.FromSlash(relPath)) || relPath == "." {
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = "invalid source path"
		return p.fail(ctx, res, res.Reason, nil)
	}

	sfi, exists, err := lstatNoSymlink(p.Inbox, relPath)
	if err != nil {
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = "unsafe or unreadable source path: " + err.Error()
		return p.fail(ctx, res, res.Reason, err)
	}
	if !exists {
		return res, os.ErrNotExist
	}
	res.SourceSize = sfi.Size()
	res.Bytes = sfi.Size()
	if !sfi.Mode().IsRegular() {
		reason := "not a regular file"
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = reason
		return p.fail(ctx, res, reason, nil)
	}

	absSource := filepath.Join(p.Inbox.Name(), filepath.FromSlash(relPath))
	extractCtx, extractSpan := p.tracer().Start(ctx, "extract_tags",
		trace.WithAttributes(attribute.String("podcast.source_path", relPath)))
	t, err := p.Tags.Extract(absSource)
	if err != nil {
		recordSpanError(extractSpan, err)
		extractSpan.End()
		reason := "metadata extraction failed"
		switch {
		case errors.Is(err, tags.ErrUnsupported):
			reason = "unsupported file type"
		case errors.Is(err, tags.ErrCorrupt):
			reason = "corrupt or unreadable audio file"
		}
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = reason
		if err != nil {
			res.Reason += ": " + err.Error()
		}
		return p.fail(ctx, res, res.Reason, err)
	}
	extractSpan.End()
	_ = extractCtx

	f := fields.Resolve(t, relPath, sfi.ModTime())
	destSlash, err := p.Cfg.ParsedTemplate.Render(f)
	if err != nil {
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = "destination template failed: " + err.Error()
		return p.fail(ctx, res, res.Reason, err)
	}
	if !filepath.IsLocal(filepath.FromSlash(destSlash)) {
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = "destination path is not local"
		return p.fail(ctx, res, res.Reason, nil)
	}
	res.Destination = destSlash
	res.ShowName = f.Show
	res.EpisodeTitle = f.Title

	moveCtx, moveSpan := p.tracer().Start(ctx, "move",
		trace.WithAttributes(
			attribute.String("podcast.source_path", relPath),
			attribute.String("podcast.destination_path", destSlash),
		))
	defer func() {
		moveSpan.SetAttributes(
			attribute.String("podcast.outcome", string(res.Outcome)),
			attribute.String("podcast.reason", res.Reason),
			attribute.String("podcast.moved_to", res.MovedTo),
			attribute.Int64("podcast.bytes", res.Bytes),
		)
		if retErr != nil {
			recordSpanError(moveSpan, retErr)
		} else if res.Outcome == OutcomeFailed || res.Outcome == OutcomeWouldFail {
			if res.Reason != "" {
				recordSpanError(moveSpan, errors.New(res.Reason))
			}
		}
		moveSpan.End()
	}()

	// Collision/duplicate decision loop (handles a race where the destination
	// appears between check and Move).
	for attempt := 0; attempt < 4; attempt++ {
		if err := moveCtx.Err(); err != nil {
			return res, err
		}
		dfi, dexists, err := lstatNoSymlink(p.Outbox, destSlash)
		if err != nil {
			res.Outcome = outcomeForFail(p.Cfg.DryRun)
			res.Reason = "cannot inspect destination: " + err.Error()
			return p.fail(moveCtx, res, res.Reason, err)
		}
		if dexists {
			return p.handleExisting(moveCtx, res, relPath, destSlash, dfi)
		}
		if p.Cfg.DryRun {
			res.Outcome = OutcomeWouldMove
			res.MovedTo = destSlash
			return res, nil
		}
		err = p.Mover.Move(moveCtx, p.Inbox, p.Outbox, relPath, destSlash)
		if err == nil {
			p.cleanupEmptyParents(relPath)
			res.Outcome = OutcomeMoved
			res.MovedTo = destSlash
			return res, nil
		}
		if errors.Is(err, mover.ErrDestinationExists) {
			continue
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return res, err
		}
		res.Outcome = outcomeForFail(p.Cfg.DryRun)
		res.Reason = "move failed: " + err.Error()
		return p.fail(moveCtx, res, res.Reason, err)
	}
	res.Outcome = outcomeForFail(p.Cfg.DryRun)
	res.Reason = "destination repeatedly appeared during placement"
	return p.fail(moveCtx, res, res.Reason, nil)
}

func (p *Processor) handleExisting(ctx context.Context, res Result, relPath, destSlash string, dfi os.FileInfo) (Result, error) {
	if dfi.Mode().IsRegular() {
		identical, err := mover.FilesIdentical(p.Inbox, relPath, p.Outbox, destSlash)
		if err != nil {
			res.Outcome = outcomeForFail(p.Cfg.DryRun)
			res.Reason = "cannot compare existing destination: " + err.Error()
			return p.fail(ctx, res, res.Reason, err)
		}
		if identical {
			if p.Cfg.DryRun {
				res.Outcome = OutcomeWouldDuplicate
				res.MovedTo = destSlash
				res.Reason = "destination already exists and is byte-identical"
				return res, nil
			}
			if err := p.Inbox.Remove(relPath); err != nil {
				res.Outcome = OutcomeFailed
				res.Reason = "duplicate destination but failed to remove inbox copy: " + err.Error()
				return res, err
			}
			p.cleanupEmptyParents(relPath)
			res.Outcome = OutcomeDuplicate
			res.MovedTo = destSlash
			res.Reason = "destination already exists and is byte-identical"
			res.Bytes = 0
			return res, nil
		}
	}
	// Different content or non-regular existing destination: quarantine the
	// new file under _conflicts with a timestamp suffix; never overwrite.
	if p.Cfg.DryRun {
		res.Outcome = OutcomeWouldConflict
		res.Reason = "destination exists with different content"
		return res, nil
	}
	conflictRel, err := p.conflictPath(relPath)
	if err != nil {
		res.Outcome = OutcomeFailed
		res.Reason = "cannot choose conflict path: " + err.Error()
		return res, err
	}
	if err := p.Mover.MoveNoMeta(ctx, p.Inbox, p.Inbox, relPath, conflictRel); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return res, err
		}
		res.Outcome = OutcomeFailed
		res.Reason = "failed to move conflict copy: " + err.Error()
		return res, err
	}
	p.cleanupEmptyParents(relPath)
	res.Outcome = OutcomeConflict
	res.MovedTo = conflictRel
	res.Reason = "destination exists with different content"
	return res, nil
}

func (p *Processor) conflictPath(relPath string) (string, error) {
	dir := filepath.Dir(filepath.FromSlash(relPath))
	if dir == "." {
		dir = ""
	}
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	ts := p.now().UTC().Format("20060102T150405Z")
	for i := 0; i < 1000; i++ {
		name := stem + "." + ts + ext
		if i > 0 {
			name = fmt.Sprintf("%s.%s-%d%s", stem, ts, i+1, ext)
		}
		rel := filepath.ToSlash(filepath.Join(inbox.ConflictsDir, dir, name))
		_, exists, err := lstatNoSymlink(p.Inbox, rel)
		if err != nil {
			return "", err
		}
		if !exists {
			return rel, nil
		}
	}
	return "", errors.New("exhausted conflict name suffixes")
}

func (p *Processor) fail(ctx context.Context, res Result, reason string, cause error) (Result, error) {
	res.Reason = reason
	if p.Cfg.DryRun {
		res.Outcome = OutcomeWouldFail
		return res, nil
	}
	relPath := res.Source
	failedRel, err := p.failedPath(relPath)
	if err != nil {
		res.Outcome = OutcomeFailed
		return res, err
	}
	if err := p.Mover.MoveNoMeta(ctx, p.Inbox, p.Inbox, relPath, failedRel); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return res, err
		}
		res.Outcome = OutcomeFailed
		res.Reason = reason + "; additionally failed to move to _failed: " + err.Error()
		return res, err
	}
	sidecarRel := failedRel + ".reason.txt"
	content := fmt.Sprintf("Timestamp: %s\nOriginal path: %s\nReason: %s\n",
		p.now().UTC().Format(time.RFC3339), relPath, reason)
	if cause != nil {
		content += fmt.Sprintf("Detail: %v\n", cause)
	}
	f, werr := p.Inbox.OpenFile(filepath.FromSlash(sidecarRel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o664)
	if werr != nil {
		res.Outcome = OutcomeFailed
		res.Reason = reason + "; failed to write reason sidecar: " + werr.Error()
		return res, werr
	}
	if _, werr := f.WriteString(content); werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		res.Outcome = OutcomeFailed
		res.Reason = reason + "; failed to write reason sidecar: " + werr.Error()
		return res, werr
	}
	p.cleanupEmptyParents(relPath)
	res.Outcome = OutcomeFailed
	res.MovedTo = failedRel
	res.Bytes = 0
	return res, nil
}

func (p *Processor) failedPath(relPath string) (string, error) {
	dir := filepath.Dir(filepath.FromSlash(relPath))
	if dir == "." {
		dir = ""
	}
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	ts := p.now().UTC().Format("20060102T150405Z")
	for i := 0; i < 1000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s.%s-%d%s", stem, ts, i+1, ext)
		} else {
			// If the original relative path is already occupied in _failed,
			// use the timestamped form.
			cand := filepath.ToSlash(filepath.Join(inbox.FailedDir, dir, name))
			_, fexists, err := lstatNoSymlink(p.Inbox, cand)
			if err != nil {
				return "", err
			}
			_, sexists, err := lstatNoSymlink(p.Inbox, cand+".reason.txt")
			if err != nil {
				return "", err
			}
			if !fexists && !sexists {
				return cand, nil
			}
			continue
		}
		cand := filepath.ToSlash(filepath.Join(inbox.FailedDir, dir, name))
		_, fexists, err := lstatNoSymlink(p.Inbox, cand)
		if err != nil {
			return "", err
		}
		_, sexists, err := lstatNoSymlink(p.Inbox, cand+".reason.txt")
		if err != nil {
			return "", err
		}
		if !fexists && !sexists {
			return cand, nil
		}
	}
	return "", errors.New("exhausted failed name suffixes")
}

func (p *Processor) cleanupEmptyParents(relPath string) {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(relPath)))
	for dir != "." && dir != "" {
		if dir == inbox.FailedDir || dir == inbox.ConflictsDir {
			return
		}
		if err := p.Inbox.Remove(filepath.FromSlash(dir)); err != nil {
			return
		}
		dir = filepath.ToSlash(filepath.Dir(filepath.FromSlash(dir)))
	}
}

func outcomeForFail(dryRun bool) Outcome {
	if dryRun {
		return OutcomeWouldFail
	}
	return OutcomeFailed
}

// lstatNoSymlink stats rel under root while rejecting symlinks in any
// component. If an intermediate or final path does not exist it returns
// exists=false with a nil error.
func lstatNoSymlink(root *os.Root, rel string) (os.FileInfo, bool, error) {
	rel = filepath.ToSlash(filepath.Clean(rel))
	if !filepath.IsLocal(filepath.FromSlash(rel)) || rel == "." {
		return nil, false, fmt.Errorf("unsafe relative path %q", rel)
	}
	parts := strings.Split(rel, "/")
	cur := ""
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, false, fmt.Errorf("unsafe path component in %q", rel)
		}
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		fi, err := root.Lstat(filepath.FromSlash(cur))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, false, nil
			}
			return nil, false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("symlink component %q", cur)
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return nil, false, fmt.Errorf("path component %q is not a directory", cur)
		}
		if i == len(parts)-1 {
			return fi, true, nil
		}
	}
	return nil, false, nil
}

func recordSpanError(span trace.Span, err error) {
	if span == nil || err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
