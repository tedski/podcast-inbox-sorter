package mover

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMoveSameFilesystemNoOverwrite(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	writeFile(t, in, "show/ep.mp3", "hello")
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o640, 0o750|os.ModeSetgid, os.Geteuid(), os.Getegid())

	if err := m.Move(context.Background(), inRoot, outRoot, "show/ep.mp3", "Show/Episode.mp3"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if _, err := os.Stat(filepath.Join(in, "show/ep.mp3")); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(out, "Show/Episode.mp3"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("dest data=%q err=%v", data, err)
	}
	fi, err := os.Stat(filepath.Join(out, "Show/Episode.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("file mode = %v, want 0640", fi.Mode().Perm())
	}
	dfi, err := os.Stat(filepath.Join(out, "Show"))
	if err != nil {
		t.Fatal(err)
	}
	if dfi.Mode().Perm() != 0o750 || dfi.Mode()&os.ModeSetgid == 0 {
		t.Errorf("dir mode = %v, want 02750", dfi.Mode())
	}
}

func TestMoveDestinationExists(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	writeFile(t, in, "ep.mp3", "new")
	writeFile(t, out, "Show/ep.mp3", "existing")
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o664, 0o775, os.Geteuid(), os.Getegid())

	err := m.Move(context.Background(), inRoot, outRoot, "ep.mp3", "Show/ep.mp3")
	if !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("err = %v, want ErrDestinationExists", err)
	}
	data, _ := os.ReadFile(filepath.Join(out, "Show/ep.mp3"))
	if string(data) != "existing" {
		t.Fatalf("destination overwritten: %q", data)
	}
	if _, err := os.Stat(filepath.Join(in, "ep.mp3")); err != nil {
		t.Fatalf("source lost: %v", err)
	}
}

func TestEnsureDirDoesNotModifyExisting(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, root)
	m := New(0o664, 0o775|os.ModeSetgid, os.Geteuid(), os.Getegid())
	if err := m.EnsureDir(r, "existing/new"); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(existing)
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("existing dir mode changed to %o", fi.Mode().Perm())
	}
	nfi, _ := os.Stat(filepath.Join(existing, "new"))
	if nfi.Mode().Perm() != 0o775 || nfi.Mode()&os.ModeSetgid == 0 {
		t.Errorf("new dir mode = %v", nfi.Mode())
	}
}

func TestEnsureDirRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, root)
	m := New(0o664, 0o775, os.Geteuid(), os.Getegid())
	if err := m.EnsureDir(r, "link/new"); err == nil {
		t.Fatal("EnsureDir followed a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatal("directory created outside root")
	}
}

func TestHashAndIdentical(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	writeFile(t, a, "x", "same")
	writeFile(t, b, "x", "same")
	writeFile(t, b, "y", "different")
	ar := openRoot(t, a)
	br := openRoot(t, b)
	n, h1, err := HashFile(ar, "x")
	if err != nil || n != 4 {
		t.Fatalf("HashFile n=%d err=%v", n, err)
	}
	_, h2, err := HashFile(br, "x")
	if err != nil || h1 != h2 {
		t.Fatalf("hash mismatch: %v", err)
	}
	ok, err := FilesIdentical(ar, "x", br, "x")
	if err != nil || !ok {
		t.Fatalf("identical = %v, %v", ok, err)
	}
	ok, err = FilesIdentical(ar, "x", br, "y")
	if err != nil || ok {
		t.Fatalf("differing files reported identical: %v, %v", ok, err)
	}
}

func TestCopyMoveFallback(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	content := strings.Repeat("0123456789abcdef", 4096)
	writeFile(t, in, "folder/ep.mp3", content)
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o640, 0o775|os.ModeSetgid, os.Geteuid(), os.Getegid())
	sfi, err := inRoot.Lstat("folder/ep.mp3")
	if err != nil {
		t.Fatal(err)
	}
	// Pre-create a stale deterministic temp file to verify it is cleaned/replaced.
	tempRel := TempRel("folder/ep.mp3", "Show/ep.mp3")
	if err := os.MkdirAll(filepath.Join(out, "Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, filepath.FromSlash(tempRel)), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.copyMove(context.Background(), inRoot, outRoot, "folder/ep.mp3", "Show/ep.mp3", sfi, true); err != nil {
		t.Fatalf("copyMove: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(out, "Show/ep.mp3"))
	if err != nil || string(got) != content {
		t.Fatalf("dest mismatch err=%v", err)
	}
	entry, err := os.ReadDir(filepath.Join(out, "Show"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entry {
		if strings.HasPrefix(e.Name(), ".podcast-sorter.") {
			t.Errorf("leftover temp %q", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(in, "folder/ep.mp3")); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(out, "Other"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, out, "Other/existing.mp3", "keep")
	if err := os.WriteFile(filepath.Join(in, "other.mp3"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	sfi2, _ := inRoot.Lstat("other.mp3")
	err = m.copyMove(context.Background(), inRoot, outRoot, "other.mp3", "Other/existing.mp3", sfi2, true)
	if !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("copy collision err=%v", err)
	}
	data, _ := os.ReadFile(filepath.Join(out, "Other/existing.mp3"))
	if string(data) != "keep" {
		t.Fatal("destination overwritten by copyMove")
	}
}

func TestCopyMoveCanceledAndSourceChanged(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	writeFile(t, in, "ep.mp3", "content")
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o664, 0o775, os.Geteuid(), os.Getegid())
	sfi, _ := inRoot.Lstat("ep.mp3")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.copyMove(ctx, inRoot, outRoot, "ep.mp3", "Show/ep.mp3", sfi, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want canceled", err)
	}
	if _, err := os.Stat(filepath.Join(in, "ep.mp3")); err != nil {
		t.Fatalf("source lost on cancel: %v", err)
	}

	// Modify source after stat to simulate a concurrent write.
	if err := os.WriteFile(filepath.Join(in, "ep.mp3"), []byte("changed-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.copyMove(context.Background(), inRoot, outRoot, "ep.mp3", "Show/ep.mp3", sfi, true); err == nil {
		t.Fatal("expected source-changed error")
	}
	if _, err := os.Stat(filepath.Join(out, "Show/ep.mp3")); !os.IsNotExist(err) {
		t.Fatal("destination created despite source change")
	}
}

func TestMoveNoMetaSkipsModeChange(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	writeFile(t, in, "ep.mp3", "x")
	if err := os.Chmod(filepath.Join(in, "ep.mp3"), 0o600); err != nil {
		t.Fatal(err)
	}
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o664, 0o775, os.Geteuid(), os.Getegid())
	if err := m.MoveNoMeta(context.Background(), inRoot, outRoot, "ep.mp3", "Quarantine/ep.mp3"); err != nil {
		t.Fatalf("MoveNoMeta: %v", err)
	}
	fi, err := os.Stat(filepath.Join(out, "Quarantine/ep.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want unchanged 0600", fi.Mode().Perm())
	}
}

func TestMoveFallsBackToCopyOnCrossDeviceRename(t *testing.T) {
	in := t.TempDir()
	out := t.TempDir()
	writeFile(t, in, "ep.mp3", "cross-device")
	inRoot := openRoot(t, in)
	outRoot := openRoot(t, out)
	m := New(0o664, 0o775, os.Geteuid(), os.Getegid())

	old := renameFn
	renameFn = func(srcRoot, srcRel, dstRoot, dstRel string) (bool, error) {
		if srcRoot != dstRoot {
			return true, ErrCrossDevice
		}
		return old(srcRoot, srcRel, dstRoot, dstRel)
	}
	defer func() { renameFn = old }()

	if err := m.Move(context.Background(), inRoot, outRoot, "ep.mp3", "Show/ep.mp3"); err != nil {
		t.Fatalf("Move with EXDEV: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(out, "Show/ep.mp3"))
	if err != nil || string(data) != "cross-device" {
		t.Fatalf("dest data=%q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(in, "ep.mp3")); !os.IsNotExist(err) {
		t.Fatalf("source still exists after EXDEV fallback: %v", err)
	}
}
