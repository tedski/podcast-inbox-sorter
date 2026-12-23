// Package mover implements safe, no-overwrite file placement with atomic
// rename on the same filesystem and copy/fsync/verify/rename/unlink across
// filesystems (PRD F13-F15, F19).
package mover

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrDestinationExists is returned when the destination path already exists.
// The caller must re-run its duplicate/conflict decision without overwriting.
var ErrDestinationExists = errors.New("destination already exists")

// ErrCrossDevice indicates rename/link failed with EXDEV (for example two
// bind mounts of the same filesystem inside a container). The mover falls back
// to the copy-verify-rename-remove path.
var ErrCrossDevice = errors.New("cross-device link")

// renameFn is a test hook around the platform no-replace rename primitive.
var renameFn = renameNoReplaceDirfd

// Mover performs safe file moves and metadata application.
type Mover struct {
	FileMode os.FileMode
	DirMode  os.FileMode
	UID      int
	GID      int
}

// New creates a Mover with the configured file/dir modes and target ownership.
func New(fileMode, dirMode os.FileMode, uid, gid int) *Mover {
	return &Mover{FileMode: fileMode, DirMode: dirMode, UID: uid, GID: gid}
}

// EnsureDir creates relDir under root component by component, applying DirMode
// and ownership to newly created directories. Existing directories are not
// modified. Symlink components are rejected.
func (m *Mover) EnsureDir(root *os.Root, relDir string) error {
	relDir = filepath.ToSlash(filepath.Clean(relDir))
	if relDir == "." || relDir == "" {
		return nil
	}
	if !filepath.IsLocal(filepath.FromSlash(relDir)) {
		return fmt.Errorf("refusing non-local directory %q", relDir)
	}
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return fmt.Errorf("refusing traversal component in %q", relDir)
		}
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		fi, err := root.Lstat(cur)
		if err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing symlink directory component %q", cur)
			}
			if !fi.IsDir() {
				return fmt.Errorf("path component %q is not a directory", cur)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("stat %q: %w", cur, err)
		}
		if err := root.Mkdir(cur, m.DirMode.Perm()); err != nil && !os.IsExist(err) {
			return fmt.Errorf("mkdir %q: %w", cur, err)
		}
		// Mkdir is subject to umask; force the exact configured mode.
		if err := root.Chmod(cur, m.DirMode); err != nil {
			return fmt.Errorf("chmod %q: %w", cur, err)
		}
		if err := m.applyOwner(root, cur, true); err != nil {
			return err
		}
	}
	return nil
}

// ApplyMetadata ensures rel has the configured mode and ownership. It skips
// chmod/chown when the file already matches, so EPERM is only surfaced when a
// change is actually required.
func (m *Mover) ApplyMetadata(root *os.Root, rel string) error {
	return m.applyMetadata(root, rel)
}

func (m *Mover) applyMetadata(root *os.Root, rel string) error {
	fi, err := root.Lstat(rel)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing metadata change on symlink %q", rel)
	}
	desired := m.FileMode
	if fi.IsDir() {
		desired = m.DirMode
	}
	if modeKey(fi.Mode()) != modeKey(desired) {
		if err := root.Chmod(rel, desired); err != nil {
			return fmt.Errorf("chmod %q to %v: %w", rel, desired, err)
		}
	}
	return m.applyOwner(root, rel, fi.IsDir())
}

func (m *Mover) applyOwner(root *os.Root, rel string, isDir bool) error {
	fi, err := root.Lstat(rel)
	if err != nil {
		return err
	}
	uid, gid, ok := owner(fi)
	if !ok {
		return nil
	}
	if uid == m.UID && gid == m.GID {
		return nil
	}
	if err := root.Chown(rel, m.UID, m.GID); err != nil {
		return fmt.Errorf("chown %q to %d:%d: %w", rel, m.UID, m.GID, err)
	}
	_ = isDir
	return nil
}

func modeKey(fi os.FileMode) os.FileMode {
	return fi.Perm() | (fi & (os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
}

func owner(fi os.FileInfo) (int, int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// HashFile returns the size and SHA-256 digest of rel under root, streaming
// the file.
func HashFile(root *os.Root, rel string) (int64, [32]byte, error) {
	var zero [32]byte
	f, err := root.Open(rel)
	if err != nil {
		return 0, zero, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, zero, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return n, sum, nil
}

// FilesIdentical compares two files by size first, then streaming SHA-256.
func FilesIdentical(srcRoot *os.Root, srcRel string, dstRoot *os.Root, dstRel string) (bool, error) {
	sfi, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return false, err
	}
	dfi, err := dstRoot.Lstat(dstRel)
	if err != nil {
		return false, err
	}
	if !dfi.Mode().IsRegular() {
		return false, nil
	}
	if sfi.Size() != dfi.Size() {
		return false, nil
	}
	sn, sh, err := HashFile(srcRoot, srcRel)
	if err != nil {
		return false, err
	}
	dn, dh, err := HashFile(dstRoot, dstRel)
	if err != nil {
		return false, err
	}
	return sn == dn && sh == dh, nil
}

// TempRel returns the deterministic hidden temp path used for cross-filesystem
// copies in the destination directory.
func TempRel(srcRel, dstRel string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(srcRel)))
	name := ".podcast-sorter." + hex.EncodeToString(sum[:8]) + ".tmp"
	return filepath.ToSlash(filepath.Join(filepath.ToSlash(filepath.Dir(dstRel)), name))
}

// Move places srcRel from srcRoot at dstRel under dstRoot without overwriting
// an existing destination. Same-filesystem moves use an atomic no-replace
// rename; cross-filesystem moves copy to a hidden temp file, fsync, verify,
// no-replace rename, then remove the source.
func (m *Mover) Move(ctx context.Context, srcRoot, dstRoot *os.Root, srcRel, dstRel string) error {
	return m.move(ctx, srcRoot, dstRoot, srcRel, dstRel, true)
}

// MoveNoMeta moves a file without changing its mode or ownership. It is used
// for quarantining files into _failed/_conflicts, where a permission error on
// chmod/chown must not prevent the file from being moved out of the inbox.
func (m *Mover) MoveNoMeta(ctx context.Context, srcRoot, dstRoot *os.Root, srcRel, dstRel string) error {
	return m.move(ctx, srcRoot, dstRoot, srcRel, dstRel, false)
}

func (m *Mover) move(ctx context.Context, srcRoot, dstRoot *os.Root, srcRel, dstRel string, applyMeta bool) error {
	srcRel = filepath.ToSlash(filepath.Clean(srcRel))
	dstRel = filepath.ToSlash(filepath.Clean(dstRel))
	if !filepath.IsLocal(filepath.FromSlash(srcRel)) || !filepath.IsLocal(filepath.FromSlash(dstRel)) {
		return fmt.Errorf("refusing non-local move %q -> %q", srcRel, dstRel)
	}
	sfi, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return err
	}
	if sfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to move symlink %q", srcRel)
	}
	if err := m.EnsureDir(dstRoot, filepath.Dir(filepath.FromSlash(dstRel))); err != nil {
		return err
	}

	same, err := sameFilesystem(srcRoot.Name(), dstRoot.Name())
	if err != nil {
		return err
	}
	if same {
		if applyMeta && sfi.Mode().IsRegular() {
			if err := m.applyMetadata(srcRoot, srcRel); err != nil {
				return err
			}
		}
		err := m.rename(ctx, srcRoot, dstRoot, srcRel, dstRel)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrCrossDevice) {
			return err
		}
		// Same st_dev but different mount points (common with container bind
		// mounts): fall through to the copy path.
	}
	if !sfi.Mode().IsRegular() {
		return fmt.Errorf("cannot copy non-regular file %q across filesystems", srcRel)
	}
	return m.copyMove(ctx, srcRoot, dstRoot, srcRel, dstRel, sfi, applyMeta)
}

func (m *Mover) rename(ctx context.Context, srcRoot, dstRoot *os.Root, srcRel, dstRel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	handled, err := renameFn(srcRoot.Name(), srcRel, dstRoot.Name(), dstRel)
	if err != nil {
		return err
	}
	if handled {
		syncDir(filepath.Join(dstRoot.Name(), filepath.FromSlash(filepath.Dir(dstRel))))
		return nil
	}
	return linkNoReplace(srcRoot, dstRoot, srcRel, dstRel)
}

func linkNoReplace(srcRoot, dstRoot *os.Root, srcRel, dstRel string) error {
	src := filepath.Join(srcRoot.Name(), filepath.FromSlash(srcRel))
	dst := filepath.Join(dstRoot.Name(), filepath.FromSlash(dstRel))
	if err := os.Link(src, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrDestinationExists
		}
		if errors.Is(err, syscall.EXDEV) {
			return ErrCrossDevice
		}
		return fmt.Errorf("link %q -> %q: %w", srcRel, dstRel, err)
	}
	if err := os.Remove(src); err != nil {
		return fmt.Errorf("placed %q but failed to remove source %q: %w", dstRel, srcRel, err)
	}
	return nil
}

func (m *Mover) copyMove(ctx context.Context, srcRoot, dstRoot *os.Root, srcRel, dstRel string, before os.FileInfo, applyMeta bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	srcAbs := filepath.Join(srcRoot.Name(), filepath.FromSlash(srcRel))
	src, err := os.Open(srcAbs)
	if err != nil {
		return fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = src.Close() }()

	tempRel := TempRel(srcRel, dstRel)
	// Remove a stale temp from an interrupted earlier attempt.
	if err := dstRoot.Remove(tempRel); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale temp %q: %w", tempRel, err)
	}
	tmp, err := dstRoot.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, m.FileMode.Perm())
	if err != nil {
		return fmt.Errorf("create temp %q: %w", tempRel, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = dstRoot.Remove(tempRel)
		}
	}()

	if err := copyContext(ctx, tmp, src); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("fsync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp: %w", err)
	}
	if applyMeta {
		if err := m.applyMetadata(dstRoot, tempRel); err != nil {
			return err
		}
	}

	// Verify size and that the source did not change during the copy.
	tfi, err := dstRoot.Lstat(tempRel)
	if err != nil {
		return err
	}
	if tfi.Size() != before.Size() {
		return fmt.Errorf("copied size %d != source size %d", tfi.Size(), before.Size())
	}
	after, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("source changed during copy")
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.rename(ctx, dstRoot, dstRoot, tempRel, dstRel); err != nil {
		return err
	}
	cleanup = false

	if err := srcRoot.Remove(srcRel); err != nil {
		return fmt.Errorf("placed %q but failed to remove source %q: %w", dstRel, srcRel, err)
	}
	return nil
}

func copyContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

func sameFilesystem(a, b string) (bool, error) {
	afi, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bfi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	ast, ok1 := afi.Sys().(*syscall.Stat_t)
	bst, ok2 := bfi.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false, errors.New("cannot determine filesystem device")
	}
	return uint64(ast.Dev) == uint64(bst.Dev), nil
}

func syncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = f.Sync()
	_ = f.Close()
}
