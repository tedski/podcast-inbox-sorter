//go:build !linux

package mover

// renameNoReplaceDirfd is only available on Linux; other platforms use the
// portable hard-link + unlink no-replace fallback.
func renameNoReplaceDirfd(srcRoot, srcRel, dstRoot, dstRel string) (bool, error) {
	return false, nil
}
