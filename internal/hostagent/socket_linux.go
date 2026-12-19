//go:build linux

package hostagent

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// CheckSocketRoot validates an explicitly observed host socket directory. It
// does not create or chmod it. A caller must fence replacement until use.
func CheckSocketRoot(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("invalid socket root")
	}

	return verifySocketDirectory(path)
}

func verifySocketDirectory(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("socket root must not contain symlinks")
	}

	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o027 != 0 {
		return errors.New("socket root must be a non-writable owned directory")
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("socket root has unexpected owner")
	}

	return nil
}
