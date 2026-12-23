// Package inbox implements inbox ignore rules, recursive scanning, stability
// detection, and filesystem event watching (PRD F1-F5, F20).
package inbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Reserved top-level directories under the inbox root.
const (
	FailedDir    = "_failed"
	ConflictsDir = "_conflicts"
)

// Entry describes a non-directory entry found in the inbox.
type Entry struct {
	RelPath string // slash-separated path relative to the inbox root
	Size    int64
	ModTime time.Time
	Mode    fs.FileMode
	Regular bool
}

// IsIgnored reports whether a slash-separated path relative to the inbox root
// should be ignored (PRD F4). Any dot-prefixed component (including .DS_Store,
// ._* AppleDouble files, .recycle, .smbdelete*), temp suffixes, Thumbs.db,
// Samba/recycle artifacts, and reserved directories are ignored.
func IsIgnored(rel string) bool {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	rel = strings.Trim(rel, "/")
	if rel == "" || rel == "." {
		return false
	}
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, ".") {
			return true
		}
		if i == 0 && (part == FailedDir || part == ConflictsDir) {
			return true
		}
		lower := strings.ToLower(part)
		switch lower {
		case "thumbs.db", "$recycle.bin", "recycler", "@eadir", "lost+found":
			return true
		}
		switch {
		case strings.HasPrefix(lower, "~$"):
			return true
		case strings.HasSuffix(lower, ".tmp"), strings.HasSuffix(lower, ".part"):
			return true
		case strings.HasPrefix(lower, ".smbdelete"):
			return true
		}
	}
	return false
}

// Scan walks the inbox confined to root, skipping ignored entries, symlinks,
// and directories. It invokes fn for every candidate non-directory entry.
func Scan(root *os.Root, fn func(Entry) error) error {
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		rel := filepath.ToSlash(p)
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if IsIgnored(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(Entry{
			RelPath: rel,
			Size:    info.Size(),
			ModTime: info.ModTime(),
			Mode:    info.Mode(),
			Regular: info.Mode().IsRegular(),
		})
	})
}

type candidate struct {
	size      int64
	modTime   time.Time
	since     time.Time
	firstSeen time.Time
}

// Tracker tracks size/mtime stability across a settle window.
type Tracker struct {
	settle     time.Duration
	now        func() time.Time
	candidates map[string]*candidate
}

// NewTracker creates a Tracker using time.Now.
func NewTracker(settle time.Duration) *Tracker {
	return NewTrackerWithClock(settle, time.Now)
}

// NewTrackerWithClock creates a Tracker with an injectable clock for tests.
func NewTrackerWithClock(settle time.Duration, now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{
		settle:     settle,
		now:        now,
		candidates: make(map[string]*candidate),
	}
}

// Observe records an observation and reports whether the file has been stable
// for the full settle window. first is true the first time rel is seen (or
// after Reset).
func (t *Tracker) Observe(rel string, size int64, modTime time.Time) (stable bool, first bool) {
	now := t.now()
	c, ok := t.candidates[rel]
	if !ok {
		t.candidates[rel] = &candidate{size: size, modTime: modTime, since: now, firstSeen: now}
		return t.settle <= 0, true
	}
	if c.size != size || !c.modTime.Equal(modTime) {
		c.size = size
		c.modTime = modTime
		c.since = now
		return false, false
	}
	if t.settle <= 0 || now.Sub(c.since) >= t.settle {
		return true, false
	}
	return false, false
}

// Prune removes candidates not present in seen.
func (t *Tracker) Prune(seen map[string]bool) {
	for rel := range t.candidates {
		if !seen[rel] {
			delete(t.candidates, rel)
		}
	}
}

// Reset forgets a candidate so it must settle again before being retried.
func (t *Tracker) Reset(rel string) {
	delete(t.candidates, rel)
}

// Len returns the number of tracked candidates.
func (t *Tracker) Len() int { return len(t.candidates) }

// Settling returns the number of candidates still inside the settle window.
func (t *Tracker) Settling() int {
	now := t.now()
	n := 0
	for _, c := range t.candidates {
		if now.Sub(c.since) < t.settle {
			n++
		}
	}
	return n
}

// OldestAge returns the age of the oldest tracked candidate based on when it
// was first observed, or 0 when no candidates are tracked.
func (t *Tracker) OldestAge() time.Duration {
	if len(t.candidates) == 0 {
		return 0
	}
	now := t.now()
	var oldest time.Time
	for _, c := range t.candidates {
		if oldest.IsZero() || c.firstSeen.Before(oldest) {
			oldest = c.firstSeen
		}
	}
	if oldest.IsZero() || now.Before(oldest) {
		return 0
	}
	return now.Sub(oldest)
}

// NextCheck returns the shortest positive delay until a tracked candidate can
// become stable, if any.
func (t *Tracker) NextCheck() (time.Duration, bool) {
	now := t.now()
	var best time.Duration
	found := false
	for _, c := range t.candidates {
		remaining := t.settle - now.Sub(c.since)
		if remaining <= 0 {
			continue
		}
		if !found || remaining < best {
			best = remaining
			found = true
		}
	}
	return best, found
}

// Watcher watches the inbox tree recursively using fsnotify.
type Watcher struct {
	root   string
	fw     *fsnotify.Watcher
	dirs   map[string]bool
	Events <-chan fsnotify.Event
	Errors <-chan error
}

// NewWatcher creates a recursive watcher on root.
func NewWatcher(root string) (*Watcher, error) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{
		root:   filepath.Clean(root),
		fw:     fw,
		dirs:   make(map[string]bool),
		Events: fw.Events,
		Errors: fw.Errors,
	}
	if err := w.SyncWatches(); err != nil {
		_ = fw.Close()
		return nil, err
	}
	return w, nil
}

// SyncWatches adds watches for any new non-ignored directories in the tree.
func (w *Watcher) SyncWatches() error {
	return filepath.WalkDir(w.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if p == w.root {
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			return w.addDir(p)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(w.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if IsIgnored(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return w.addDir(p)
		}
		return nil
	})
}

func (w *Watcher) addDir(p string) error {
	if w.dirs[p] {
		return nil
	}
	if err := w.fw.Add(p); err != nil {
		// A directory may disappear between walk and add; treat NotExist as
		// benign and let the next scan reconcile.
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	w.dirs[p] = true
	return nil
}

// Close releases the underlying fsnotify watcher.
func (w *Watcher) Close() error {
	return w.fw.Close()
}

// IsEventRelevant reports whether a filesystem event path under root is worth
// triggering a scan for (ignored paths are filtered out).
func (w *Watcher) IsEventRelevant(path string) bool {
	rel, err := filepath.Rel(w.root, path)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		return true
	}
	return !IsIgnored(rel)
}
