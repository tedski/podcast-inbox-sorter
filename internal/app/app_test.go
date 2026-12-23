package app

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
)

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type testApp struct {
	t      *testing.T
	root   string
	inbox  string
	outbox string
	cfg    config.Config
	logs   *safeBuffer
	app    *App
	cancel context.CancelFunc
	done   chan struct{}
}

func startApp(t *testing.T, env map[string]string) *testApp {
	t.Helper()
	root := t.TempDir()
	inboxDir := filepath.Join(root, "inbox")
	outboxDir := filepath.Join(root, "outbox")
	if err := os.Mkdir(inboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{
		"INBOX_DIR":        inboxDir,
		"OUTBOX_DIR":       outboxDir,
		"SETTLE_SECONDS":   "0.05",
		"RESCAN_SECONDS":   "0.05",
		"WORKERS":          "1",
		"HEALTHCHECK_FILE": filepath.Join(root, "heartbeat"),
	}
	for k, v := range env {
		base[k] = v
	}
	cfg, err := config.Load(func(k string) string { return base[k] })
	if err != nil {
		t.Fatal(err)
	}
	logs := &safeBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = a.Run(ctx)
		close(done)
	}()
	ta := &testApp{t: t, root: root, inbox: inboxDir, outbox: outboxDir, cfg: cfg, logs: logs, app: a, cancel: cancel, done: done}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("app did not stop in time")
		}
		_ = a.Close()
	})
	return ta
}

func (a *testApp) writeInbox(rel string, data []byte) {
	a.t.Helper()
	p := filepath.Join(a.inbox, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		a.t.Fatal(err)
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "tags", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func (a *testApp) outboxExists(rel string) bool {
	_, err := os.Stat(filepath.Join(a.outbox, filepath.FromSlash(rel)))
	return err == nil
}

func (a *testApp) inboxExists(rel string) bool {
	_, err := os.Stat(filepath.Join(a.inbox, filepath.FromSlash(rel)))
	return err == nil
}

func TestAppProcessesMP3AndM4A(t *testing.T) {
	a := startApp(t, map[string]string{"WORKERS": "2"})
	a.writeInbox("drop/ep.mp3", fixture(t, "tagged.mp3"))
	a.writeInbox("ep.m4a", fixture(t, "tagged.m4a"))
	wantMP3 := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	wantM4A := "Adyashanti/The Shedding of Identity Disc 2/05 The Shedding of Identity 18.m4a"
	waitFor(t, 5*time.Second, func() bool {
		return a.outboxExists(wantMP3) && a.outboxExists(wantM4A) &&
			!a.inboxExists("drop/ep.mp3") && !a.inboxExists("ep.m4a") && !a.inboxExists("drop")
	}, "mp3 and m4a destinations")
	if a.inboxExists("drop") {
		t.Error("empty drop directory not removed")
	}
	if !a.inboxExists("_failed") || !a.inboxExists("_conflicts") {
		t.Error("reserved directories should exist at startup")
	}
}

func TestAppSlowCopyWaitsForSettle(t *testing.T) {
	a := startApp(t, map[string]string{
		"SETTLE_SECONDS": "0.08",
		"RESCAN_SECONDS": "0.05",
	})
	full := fixture(t, "tagged.mp3")
	dest := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	path := filepath.Join(a.inbox, "slow.mp3")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const chunk = 128
	for off := 0; off < len(full); off += chunk {
		end := off + chunk
		if end > len(full) {
			end = len(full)
		}
		if _, err := f.Write(full[off:end]); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if a.outboxExists(dest) {
			t.Fatal("partial file was moved before copy finished")
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return a.outboxExists(dest) && !a.inboxExists("slow.mp3")
	}, "slow copy destination after completion")
	got, err := os.ReadFile(filepath.Join(a.outbox, filepath.FromSlash(dest)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("moved file content differs from completed copy (len %d != %d)", len(got), len(full))
	}
}

func TestAppDuplicateConflictAndFailure(t *testing.T) {
	a := startApp(t, nil)
	tagged := fixture(t, "tagged.mp3")
	dest := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"

	a.writeInbox("one.mp3", tagged)
	waitFor(t, 5*time.Second, func() bool { return a.outboxExists(dest) && !a.inboxExists("one.mp3") }, "first move")

	a.writeInbox("dup/one.mp3", tagged)
	waitFor(t, 5*time.Second, func() bool { return !a.inboxExists("dup/one.mp3") && !a.inboxExists("dup") }, "duplicate removal")
	logs := a.logs.String()
	if !strings.Contains(logs, `"event":"duplicate"`) {
		t.Errorf("expected duplicate log event, logs=%s", logs)
	}

	// Same tags, different bytes => conflict under _conflicts/.
	modified := append(append([]byte(nil), tagged...), []byte("extra")...)
	a.writeInbox("conf/ep.mp3", modified)
	waitFor(t, 5*time.Second, func() bool {
		return !a.inboxExists("conf/ep.mp3")
	}, "conflict move")
	matches, _ := filepath.Glob(filepath.Join(a.inbox, "_conflicts", "conf", "ep.*.mp3"))
	if len(matches) != 1 {
		t.Fatalf("conflict files = %v, want 1", matches)
	}

	a.writeInbox("bad/notes.txt", []byte("hello"))
	waitFor(t, 5*time.Second, func() bool {
		return a.inboxExists("_failed/bad/notes.txt") && a.inboxExists("_failed/bad/notes.txt.reason.txt") && !a.inboxExists("bad")
	}, "failed file, reason sidecar, and source parent cleanup")
}

func TestAppRestartCompletesBatch(t *testing.T) {
	a := startApp(t, map[string]string{"SETTLE_SECONDS": "0.03", "RESCAN_SECONDS": "0.05"})
	untagged := fixture(t, "untagged.mp3")
	var dests []string
	for _, name := range []string{"Show_A/Ep_One.mp3", "Show_B/Ep_Two.mp3", "Show_C/Ep_Three.mp3"} {
		a.writeInbox(name, untagged)
		dir := filepath.Dir(name)
		stem := strings.TrimSuffix(filepath.Base(name), ".mp3")
		dests = append(dests, filepath.ToSlash(filepath.Join(dir, strings.ReplaceAll(stem, "_", " ")+".mp3")))
	}
	// Stop once at least one destination exists, then restart against the same dirs.
	waitFor(t, 5*time.Second, func() bool {
		for _, d := range dests {
			if a.outboxExists(d) {
				return true
			}
		}
		return false
	}, "first file processed")
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
		t.Fatal("first app run did not stop")
	}

	// Start a second App against the same directories.
	a2, err := New(a.cfg, slog.New(slog.NewJSONHandler(&safeBuffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a2.Close() }()
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		_ = a2.Run(ctx2)
		close(done2)
	}()
	defer func() {
		cancel2()
		select {
		case <-done2:
		case <-time.After(5 * time.Second):
			t.Error("second app run did not stop")
		}
	}()

	waitFor(t, 5*time.Second, func() bool {
		for _, d := range dests {
			if !a.outboxExists(d) {
				return false
			}
		}
		return true
	}, "all files processed after restart")
	for _, d := range dests {
		got, err := os.ReadFile(filepath.Join(a.outbox, filepath.FromSlash(d)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, untagged) {
			t.Fatalf("destination %s corrupt after restart", d)
		}
	}
}

func TestAppDryRun(t *testing.T) {
	a := startApp(t, map[string]string{"DRY_RUN": "true"})
	a.writeInbox("ep.mp3", fixture(t, "tagged.mp3"))
	waitFor(t, 5*time.Second, func() bool {
		return strings.Contains(a.logs.String(), `"event":"would_move"`)
	}, "dry-run would_move log")
	dest := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	if a.outboxExists(dest) {
		t.Error("dry run created destination")
	}
	if !a.inboxExists("ep.mp3") {
		t.Error("dry run removed source")
	}
	if a.inboxExists("_failed") || a.inboxExists("_conflicts") {
		t.Error("dry run created reserved directories")
	}
}

func TestAppWorkersProcessMultipleFiles(t *testing.T) {
	a := startApp(t, map[string]string{"WORKERS": "2"})
	untagged := fixture(t, "untagged.mp3")
	names := []string{"A/Ep_1.mp3", "B/Ep_2.mp3", "C/Ep_3.mp3", "D/Ep_4.mp3", "E/Ep_5.mp3"}
	var dests []string
	for _, n := range names {
		a.writeInbox(n, untagged)
		dir := filepath.Dir(n)
		stem := strings.ReplaceAll(strings.TrimSuffix(filepath.Base(n), ".mp3"), "_", " ")
		dests = append(dests, filepath.ToSlash(filepath.Join(dir, stem+".mp3")))
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, d := range dests {
			if !a.outboxExists(d) {
				return false
			}
		}
		return true
	}, "all worker-processed files")
}
