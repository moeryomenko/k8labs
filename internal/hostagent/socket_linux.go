//go:build linux

package hostagent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	invalidSocketRootMessage  = "invalid socket root"
	unownedSocketRootMessage  = "HostAgent API socket root is not an owned directory: %s"
	createdOwnerMismatchError = "HostAgent API socket root is not owned by the calling user: %s"
	socketRootDirectoryMode   = 0o750
)

// CheckSocketRoot validates an explicitly observed host socket directory. It
// does not create or chmod it. A caller must fence replacement until use.
func CheckSocketRoot(path string) error {
	if !validSocketRootPath(path) {
		return errors.New(invalidSocketRootMessage)
	}

	return verifySocketDirectory(path)
}

// EnsureSocketRoot creates missing components of the HostAgent API socket root
// without following symlinks, verifies the final directory belongs to the
// effective user, and sets its mode to 0750. Existing ancestors are tolerated;
// directories created or traversed after creating a parent must be owned by
// the effective user.
func EnsureSocketRoot(path string) error {
	return ensureSocketRoot(path, socketRootOps{
		lstat: os.Lstat,
		mkdir: os.Mkdir,
		chmod: os.Chmod,
	}, os.Geteuid())
}

// EnsureRecordedSocketRoot recreates the API socket root recorded in
// <agentRoot>/settings.json and returns its path. Callers must supply an
// explicitly owned agent root; no service operation is performed.
func EnsureRecordedSocketRoot(agentRoot string) (string, error) {
	settings, err := ReadAgentSettings(agentRoot)
	if err != nil {
		return "", err
	}

	if err := EnsureSocketRoot(settings.SocketRoot); err != nil {
		return "", err
	}

	return settings.SocketRoot, nil
}

func validSocketRootPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

type socketRootOps struct {
	lstat func(string) (os.FileInfo, error)
	mkdir func(string, os.FileMode) error
	chmod func(string, os.FileMode) error
}

func ensureSocketRoot(path string, ops socketRootOps, uid int) error {
	if !validSocketRootPath(path) {
		return errors.New(invalidSocketRootMessage)
	}

	if err := ensureSocketRootAncestors(path, ops, uid); err != nil {
		return err
	}

	return ensureSocketRootDirectory(path, ops, uid)
}

func ensureSocketRootAncestors(path string, ops socketRootOps, uid int) error {
	created := false
	current := string(filepath.Separator)

	if _, err := ensureSocketRootComponent(current, ops, uid, false); err != nil {
		return err
	}

	for component := range strings.SplitSeq(path[1:], string(filepath.Separator)) {
		current = filepath.Join(current, component)

		next, err := ensureSocketRootComponent(current, ops, uid, created)
		if err != nil {
			return err
		}

		created = next
	}

	return nil
}

func ensureSocketRootComponent(path string, ops socketRootOps, uid int, created bool) (bool, error) {
	info, err := ops.lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return createSocketRootComponent(path, ops, created)
		}

		return created, fmt.Errorf("inspect HostAgent API socket root %s: %w", path, err)
	}

	if !info.IsDir() {
		return created, fmt.Errorf(unownedSocketRootMessage, path)
	}

	if created && !socketRootOwnedBy(info, uid) {
		return created, fmt.Errorf(createdOwnerMismatchError, path)
	}

	return created, nil
}

func createSocketRootComponent(path string, ops socketRootOps, created bool) (bool, error) {
	if err := ops.mkdir(path, socketRootDirectoryMode); err != nil {
		return created, fmt.Errorf("create HostAgent API socket root %s: %w", path, err)
	}

	return true, nil
}

func ensureSocketRootDirectory(path string, ops socketRootOps, uid int) error {
	info, err := ops.lstat(path)
	if err != nil {
		return fmt.Errorf("inspect HostAgent API socket root %s: %w", path, err)
	}

	if !info.IsDir() || !socketRootOwnedBy(info, uid) {
		return fmt.Errorf(unownedSocketRootMessage, path)
	}

	if info.Mode().Perm() == socketRootDirectoryMode {
		return nil
	}

	if err := ops.chmod(path, socketRootDirectoryMode); err != nil {
		return fmt.Errorf("set HostAgent API socket root mode %s: %w", path, err)
	}

	return nil
}

func socketRootOwnedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)

	return ok && int64(stat.Uid) == int64(uid)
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
