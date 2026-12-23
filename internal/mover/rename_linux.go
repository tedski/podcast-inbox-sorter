//go:build linux

package mover

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// renameNoReplaceDirfd uses renameat2(RENAME_NOREPLACE) with dirfds opened via
// a no-symlink component walk. It returns handled=false when the filesystem or
// kernel does not support renameat2, letting the caller fall back to link+unlink.
func renameNoReplaceDirfd(srcRoot, srcRel, dstRoot, dstRel string) (handled bool, err error) {
	srcDirRel, srcBase := filepath.Split(filepath.FromSlash(srcRel))
	dstDirRel, dstBase := filepath.Split(filepath.FromSlash(dstRel))
	srcDirfd, err := openDirNoSymlink(srcRoot, srcDirRel)
	if err != nil {
		return true, err
	}
	defer func() { _ = unix.Close(srcDirfd) }()
	dstDirfd, err := openDirNoSymlink(dstRoot, dstDirRel)
	if err != nil {
		return true, err
	}
	defer func() { _ = unix.Close(dstDirfd) }()

	err = unix.Renameat2(srcDirfd, strings.TrimSuffix(srcBase, "/"), dstDirfd, strings.TrimSuffix(dstBase, "/"), unix.RENAME_NOREPLACE)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOTEMPTY) {
		return true, ErrDestinationExists
	}
	if errors.Is(err, unix.EXDEV) {
		return true, ErrCrossDevice
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		return false, nil
	}
	return true, fmt.Errorf("rename %q -> %q: %w", srcRel, dstRel, err)
}

func openDirNoSymlink(root, relDir string) (int, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open root %q: %w", root, err)
	}
	relDir = filepath.ToSlash(filepath.Clean(relDir))
	if relDir == "." || relDir == "" {
		return fd, nil
	}
	for _, comp := range strings.Split(relDir, "/") {
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("refusing traversal in %q", relDir)
		}
		next, err := unix.Openat(fd, comp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("open directory component %q: %w", comp, err)
		}
		fd = next
	}
	return fd, nil
}
