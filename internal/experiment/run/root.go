package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// SyntheticLeaseScope isolates simulated resources from every live lab.
// The root must already exist and is resolved before deriving lock identity.
func SyntheticLeaseScope(root string) (string, ownership.Identity, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", ownership.Identity{}, err
	}

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", ownership.Identity{}, err
	}

	id := "simulation:" + resolved

	return filepath.Join(
		resolved,
		".simulation-locks",
	), ownership.Identity{
		Installation: id,
		Network:      id,
		ClusterUID:   id,
		OwnerUID:     id,
		Generation:   1,
	}, nil
}

func acquireSyntheticLease(ctx context.Context, root string) (*ownership.Lease, error) {
	dir, id, err := SyntheticLeaseScope(root)
	if err != nil {
		return nil, err
	}

	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	defer parent.Close()

	if err = parent.Mkdir(filepath.Base(dir), 0o700); err != nil && !os.IsExist(err) {
		return nil, err
	}

	info, err := parent.Lstat(filepath.Base(dir))
	if err != nil {
		return nil, err
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("simulation lease path is not a real directory")
	}

	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	lease, err := ownership.AcquireLease(
		deadline,
		dir,
		[]ownership.Scope{{Level: ownership.Host, Name: id.Installation}, {Level: ownership.Cluster, Name: id.ClusterUID}},
	)
	if err != nil {
		return nil, fmt.Errorf("simulation resources busy or unavailable: %w", err)
	}

	return lease, nil
}

// lockRoot serializes admission and recovery for the same simulation root.
func lockRoot(root string) (*os.File, error) {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), "simulation-root-lock")
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("simulation root busy: %w", err)
	}

	return f, nil
}

func unlockRoot(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }

func checkRootRecovery(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "attempt-") {
			continue
		}

		if !entry.IsDir() {
			return fmt.Errorf("invalid attempt entry %s", entry.Name())
		}

		status, err := Inspect(filepath.Join(root, entry.Name()))
		if err != nil {
			return fmt.Errorf("attempt %s requires inspection: %w", entry.Name(), err)
		}

		if status.RecoveryRequired {
			return fmt.Errorf("attempt %s requires recovery", entry.Name())
		}
	}

	return nil
}
