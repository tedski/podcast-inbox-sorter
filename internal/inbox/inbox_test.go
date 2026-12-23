package inbox

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIsIgnored(t *testing.T) {
	ignored := []string{
		".DS_Store",
		"show/.DS_Store",
		"show/._track.mp3",
		".hidden.mp3",
		".recycle/old.mp3",
		"show/file.mp3.tmp",
		"show/file.part",
		"show/~$doc.mp3",
		"show/Thumbs.db",
		"show/thumbs.db",
		"$RECYCLE.BIN/file.mp3",
		"RECYCLER/file.mp3",
		"_failed/show/file.mp3",
		"_conflicts/show/file.mp3",
		"show/.smbdeleteAAAA",
		"show/@eaDir/file.mp3",
	}
	for _, p := range ignored {
		if !IsIgnored(p) {
			t.Errorf("IsIgnored(%q) = false, want true", p)
		}
	}
	notIgnored := []string{
		"",
		".",
		"show/episode.mp3",
		"show/Episode_Final.m4a",
		"Show Name/Sub Folder/file.mp3",
		"_failed_not_reserved/file.mp3",
		"show/file.mp3.bak",
	}
	for _, p := range notIgnored {
		if IsIgnored(p) {
			t.Errorf("IsIgnored(%q) = true, want false", p)
		}
	}
}

func TestScanSkipsIgnoredAndSymlinks(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("ep.mp3", "a")
	mustWrite("show/sub/ep2.m4a", "bb")
	mustWrite(".DS_Store", "x")
	mustWrite("show/.hidden.mp3", "x")
	mustWrite("show/ep.tmp", "x")
	mustWrite("_failed/show/bad.mp3", "x")
	mustWrite("_conflicts/show/conflict.mp3", "x")
	if err := os.Symlink("ep.mp3", filepath.Join(root, "link.mp3")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("show", filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var got []string
	err = Scan(r, func(e Entry) error {
		got = append(got, e.RelPath)
		if !e.Regular {
			t.Errorf("%s reported non-regular", e.RelPath)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ep.mp3": true, "show/sub/ep2.m4a": true}
	if len(got) != len(want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	for _, p := range got {
		if !want[p] {
			t.Errorf("unexpected entry %q", p)
		}
	}
}

func TestTrackerStability(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tr := NewTrackerWithClock(10*time.Second, func() time.Time { return now })
	mtime := now.Add(-time.Minute)

	stable, first := tr.Observe("a.mp3", 100, mtime)
	if stable || !first {
		t.Fatalf("first observe = stable %v first %v", stable, first)
	}
	now = now.Add(5 * time.Second)
	if stable, _ := tr.Observe("a.mp3", 100, mtime); stable {
		t.Fatal("stable too early")
	}
	if d, ok := tr.NextCheck(); !ok || d != 5*time.Second {
		t.Fatalf("NextCheck = %v %v, want 5s", d, ok)
	}
	now = now.Add(5 * time.Second)
	if stable, _ := tr.Observe("a.mp3", 100, mtime); !stable {
		t.Fatal("not stable after settle window")
	}

	// A size change resets the settle timer.
	now = now.Add(time.Second)
	if stable, _ := tr.Observe("a.mp3", 101, mtime); stable {
		t.Fatal("stable after size change")
	}
	now = now.Add(9 * time.Second)
	if stable, _ := tr.Observe("a.mp3", 101, mtime); stable {
		t.Fatal("stable too early after reset")
	}
	now = now.Add(time.Second)
	if stable, _ := tr.Observe("a.mp3", 101, mtime); !stable {
		t.Fatal("not stable after second settle window")
	}

	if age := tr.OldestAge(); age != 21*time.Second {
		t.Errorf("OldestAge = %v, want 21s", age)
	}
	// Prune drops missing files; Reset forces re-settling.
	tr.Prune(map[string]bool{})
	if tr.Len() != 0 {
		t.Fatalf("Len = %d after prune", tr.Len())
	}
	if age := tr.OldestAge(); age != 0 {
		t.Errorf("OldestAge after prune = %v, want 0", age)
	}
	now = now.Add(time.Second)
	tr.Observe("b.mp3", 1, mtime)
	tr.Reset("b.mp3")
	if tr.Len() != 0 {
		t.Fatalf("Len = %d after reset", tr.Len())
	}
}

func TestWatcherSeesNewFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "_failed"), 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()

	if err := os.WriteFile(filepath.Join(root, "new.mp3"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-w.Events:
			if ev.Name == filepath.Join(root, "new.mp3") && w.IsEventRelevant(ev.Name) {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for fsnotify event")
		}
	}
}

func TestWatcherIgnoresReservedDirAttributes(t *testing.T) {
	root := t.TempDir()
	w, err := NewWatcher(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if w.IsEventRelevant(filepath.Join(root, "_failed", "x.mp3")) {
		t.Error("reserved _failed event should not be relevant")
	}
	if w.IsEventRelevant(filepath.Join(root, ".DS_Store")) {
		t.Error("dotfile event should not be relevant")
	}
	if !w.IsEventRelevant(filepath.Join(root, "ep.mp3")) {
		t.Error("normal event should be relevant")
	}
}
