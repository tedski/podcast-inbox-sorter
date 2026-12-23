package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/config"
	"github.com/tedski/podcast-inbox-sorter/internal/tags"
)

type fixtureEnv struct {
	t      *testing.T
	root   string
	inbox  string
	outbox string
	cfg    config.Config
	proc   *Processor
}

func newFixtureEnv(t *testing.T) *fixtureEnv {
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
	cfg, err := config.Load(func(k string) string {
		switch k {
		case "INBOX_DIR":
			return inboxDir
		case "OUTBOX_DIR":
			return outboxDir
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	inRoot, err := os.OpenRoot(inboxDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inRoot.Close() })
	outRoot, err := os.OpenRoot(outboxDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outRoot.Close() })
	proc := New(cfg, inRoot, outRoot, tags.New())
	proc.Now = func() time.Time { return time.Date(2024, 5, 6, 12, 0, 0, 0, time.UTC) }
	return &fixtureEnv{t: t, root: root, inbox: inboxDir, outbox: outboxDir, cfg: cfg, proc: proc}
}

func (e *fixtureEnv) copyFixture(dstRel, fixture string) {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "tags", "testdata", fixture))
	if err != nil {
		e.t.Fatal(err)
	}
	e.writeInbox(dstRel, data)
}

func (e *fixtureEnv) writeInbox(rel string, data []byte) {
	e.t.Helper()
	p := filepath.Join(e.inbox, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *fixtureEnv) process(rel string) (Result, error) {
	e.t.Helper()
	return e.proc.Process(context.Background(), rel)
}

func (e *fixtureEnv) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(e.outbox, filepath.FromSlash(rel)))
	return err == nil
}

func (e *fixtureEnv) inboxExists(rel string) bool {
	_, err := os.Stat(filepath.Join(e.inbox, filepath.FromSlash(rel)))
	return err == nil
}

func TestProcessMovedMP3LayoutAndCleanup(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("drop/nested/my_ep.mp3", "tagged.mp3")
	res, err := e.process("drop/nested/my_ep.mp3")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	want := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	if res.Outcome != OutcomeMoved || res.MovedTo != want || res.Destination != want {
		t.Fatalf("result = %+v, want moved to %q", res, want)
	}
	if !e.exists(want) {
		t.Fatalf("destination %q missing", want)
	}
	if e.inboxExists("drop/nested/my_ep.mp3") {
		t.Fatal("source still present")
	}
	if e.inboxExists("drop") {
		t.Fatal("empty inbox parent directories were not removed")
	}
	if _, err := os.Stat(e.inbox); err != nil {
		t.Fatal("inbox root was removed")
	}
}

func TestProcessMovedM4A(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("ep.m4a", "tagged.m4a")
	res, err := e.process("ep.m4a")
	if err != nil {
		t.Fatal(err)
	}
	want := "Adyashanti/The Shedding of Identity Disc 2/05 The Shedding of Identity 18.m4a"
	if res.Outcome != OutcomeMoved || res.MovedTo != want {
		t.Fatalf("result=%+v want %q", res, want)
	}
	if !e.exists(want) {
		t.Fatal("m4a destination missing")
	}
}

func TestProcessUntaggedFallback(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("Drop Show/My_Episode.mp3", "untagged.mp3")
	res, err := e.process("Drop Show/My_Episode.mp3")
	if err != nil {
		t.Fatal(err)
	}
	want := "Drop Show/My Episode.mp3"
	if res.Outcome != OutcomeMoved || res.MovedTo != want {
		t.Fatalf("result=%+v want %q", res, want)
	}
	if !e.exists(want) {
		t.Fatal("fallback destination missing")
	}
}

func TestProcessDuplicate(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("first.mp3", "tagged.mp3")
	if _, err := e.process("first.mp3"); err != nil {
		t.Fatal(err)
	}
	want := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	e.copyFixture("second/copy.mp3", "tagged.mp3")
	res, err := e.process("second/copy.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeDuplicate || res.MovedTo != want || res.Bytes != 0 {
		t.Fatalf("result = %+v", res)
	}
	if e.inboxExists("second/copy.mp3") {
		t.Fatal("duplicate inbox copy still present")
	}
	if !e.exists(want) {
		t.Fatal("destination missing after duplicate")
	}
	if e.inboxExists("second") {
		t.Fatal("empty duplicate parent dir not removed")
	}
}

func TestProcessConflict(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("first.mp3", "tagged.mp3")
	if _, err := e.process("first.mp3"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "tags", "testdata", "tagged.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("different-bytes")...)
	e.writeInbox("conflict/ep.mp3", data)
	res, err := e.process("conflict/ep.mp3")
	if err != nil {
		t.Fatal(err)
	}
	wantConflict := "_conflicts/conflict/ep.20240506T120000Z.mp3"
	if res.Outcome != OutcomeConflict || res.MovedTo != wantConflict {
		t.Fatalf("result = %+v, want conflict at %q", res, wantConflict)
	}
	if !e.inboxExists(wantConflict) {
		t.Fatal("conflict path missing")
	}
	if e.inboxExists("conflict/ep.mp3") {
		t.Fatal("source conflict file still in original inbox location")
	}
	if !e.exists("Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3") {
		t.Fatal("original destination missing")
	}
}

func TestProcessFailedUnsupportedAndCorrupt(t *testing.T) {
	e := newFixtureEnv(t)
	e.writeInbox("notes.txt", []byte("hello"))
	res, err := e.process("notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	failed := "_failed/notes.txt"
	if res.Outcome != OutcomeFailed || res.MovedTo != failed {
		t.Fatalf("unsupported result = %+v", res)
	}
	if !e.inboxExists(failed) || !e.inboxExists(failed+".reason.txt") {
		t.Fatal("failed file or sidecar missing")
	}
	reason, _ := os.ReadFile(filepath.Join(e.inbox, filepath.FromSlash(failed+".reason.txt")))
	if !strings.Contains(string(reason), "unsupported file type") || !strings.Contains(string(reason), "Original path: notes.txt") {
		t.Fatalf("reason sidecar = %q", reason)
	}

	e.copyFixture("sub/bad.mp3", "corrupt.mp3")
	res, err = e.process("sub/bad.mp3")
	if err != nil {
		t.Fatal(err)
	}
	failed2 := "_failed/sub/bad.mp3"
	if res.Outcome != OutcomeFailed || res.MovedTo != failed2 {
		t.Fatalf("corrupt result = %+v", res)
	}
	if !e.inboxExists(failed2) || !e.inboxExists(failed2+".reason.txt") {
		t.Fatal("corrupt failed file or sidecar missing")
	}
	if e.inboxExists("sub") {
		t.Fatal("empty source parent dir not removed")
	}
}

func TestProcessFailedCollisionUsesTimestampSuffix(t *testing.T) {
	e := newFixtureEnv(t)
	e.writeInbox("a.txt", []byte("one"))
	if _, err := e.process("a.txt"); err != nil {
		t.Fatal(err)
	}
	e.writeInbox("a.txt", []byte("two"))
	res, err := e.process("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := "_failed/a.20240506T120000Z-2.txt"
	if res.Outcome != OutcomeFailed || res.MovedTo != want {
		t.Fatalf("result = %+v, want %q", res, want)
	}
	if !e.inboxExists(want) || !e.inboxExists(want+".reason.txt") {
		t.Fatal("second failed file/sidecar missing")
	}
}

func TestProcessNonRegularFileFailed(t *testing.T) {
	e := newFixtureEnv(t)
	fifo := filepath.Join(e.inbox, "fifo.mp3")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	res, err := e.process("fifo.mp3")
	if err != nil {
		t.Fatalf("Process fifo: %v", err)
	}
	if res.Outcome != OutcomeFailed || res.MovedTo != "_failed/fifo.mp3" {
		t.Fatalf("result = %+v", res)
	}
	info, err := os.Lstat(filepath.Join(e.inbox, "_failed/fifo.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().IsRegular() {
		t.Fatal("fifo should remain non-regular")
	}
}

func TestProcessDryRun(t *testing.T) {
	e := newFixtureEnv(t)
	e.cfg.DryRun = true
	e.proc.Cfg.DryRun = true
	e.copyFixture("ep.mp3", "tagged.mp3")
	res, err := e.process("ep.mp3")
	if err != nil {
		t.Fatal(err)
	}
	want := "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3"
	if res.Outcome != OutcomeWouldMove || res.MovedTo != want || !res.DryRun {
		t.Fatalf("dry-run result = %+v", res)
	}
	if e.exists(want) {
		t.Fatal("dry run created destination")
	}
	if !e.inboxExists("ep.mp3") {
		t.Fatal("dry run removed source")
	}
	if e.inboxExists("_failed") || e.inboxExists("_conflicts") {
		t.Fatal("dry run created reserved directories")
	}

	// Duplicate dry run.
	e.writeInboxOutbox(want, filepath.Join("..", "tags", "testdata", "tagged.mp3"))
	res, err = e.process("ep.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeWouldDuplicate || !e.inboxExists("ep.mp3") {
		t.Fatalf("dry-run duplicate result = %+v", res)
	}

	// Conflict dry run.
	e.writeInbox("ep.mp3", append(mustRead(t, filepath.Join("..", "tags", "testdata", "tagged.mp3")), 'x'))
	res, err = e.process("ep.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeWouldConflict || !e.inboxExists("ep.mp3") {
		t.Fatalf("dry-run conflict result = %+v", res)
	}

	// Failure dry run.
	e.writeInbox("bad.txt", []byte("x"))
	res, err = e.process("bad.txt")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeWouldFail || !e.inboxExists("bad.txt") {
		t.Fatalf("dry-run fail result = %+v", res)
	}
}

func (e *fixtureEnv) writeInboxOutbox(rel, fixturePath string) {
	e.t.Helper()
	p := filepath.Join(e.outbox, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	data := mustRead(e.t, fixturePath)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestProcessCanceled(t *testing.T) {
	e := newFixtureEnv(t)
	e.copyFixture("ep.mp3", "tagged.mp3")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.proc.Process(ctx, "ep.mp3")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !e.inboxExists("ep.mp3") {
		t.Fatal("source moved on canceled context")
	}
}

func TestProcessSymlinkRejected(t *testing.T) {
	e := newFixtureEnv(t)
	outside := filepath.Join(e.root, "outside.mp3")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.inbox, "link.mp3")); err != nil {
		t.Fatal(err)
	}
	res, err := e.process("link.mp3")
	if err == nil {
		t.Fatalf("expected error refusing symlink, got result %+v", res)
	}
	if res.Outcome != OutcomeFailed {
		t.Fatalf("result = %+v", res)
	}
	if !e.inboxExists("link.mp3") {
		t.Fatal("symlink should remain in place rather than being followed")
	}
}
