//go:build linux

package ownership

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

type Scope struct {
	Level int
	Name  string
}

const (
	Host = iota
	Management
	Cluster
	Node
	Run
)

// Acquire takes sorted, unique scopes in host-to-run order. Lock inodes remain
// in place forever. Other writers need a common supervisor or isolated roots.
func Acquire(ctx context.Context, dir string, scopes []Scope) (func(), error) {
	lease, err := AcquireLease(ctx, dir, scopes)
	if err != nil {
		return nil, err
	}

	return lease.Release, nil
}

// Lease holds ordered locks. Files returns borrowed descriptors for inheritance;
// callers must keep the lease until every inheriting child has exited.
type Lease struct {
	files []*os.File
	mu    sync.Mutex
}

func (l *Lease) Files() []*os.File {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]*os.File(nil), l.files...)
}

// Check verifies the held locks still identify the paths other cooperators
// acquire. The caller must retain the lease throughout its operation.
func (l *Lease) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.files) == 0 {
		return errors.New("ownership lease is not held")
	}

	for _, file := range l.files {
		if err := checkLeaseFile(file); err != nil {
			return err
		}
	}

	return ctx.Err()
}

// Release is idempotent and must not run while an inheriting child is alive.
func (l *Lease) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, file := range slices.Backward(l.files) {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}

	l.files = nil
}

func AcquireLease(ctx context.Context, dir string, scopes []Scope) (*Lease, error) {
	if len(scopes) == 0 {
		return nil, fmt.Errorf("empty lease scope")
	}

	lease := &Lease{}

	var previous Scope
	for i, scope := range scopes {
		if err := validateLeaseScope(scope, previous, i); err != nil {
			lease.Release()
			return nil, err
		}

		previous = scope

		f, err := acquireLeaseFile(ctx, dir, scope)
		if err != nil {
			lease.Release()
			return nil, err
		}

		lease.files = append(lease.files, f)
	}

	if err := lease.Check(ctx); err != nil {
		lease.Release()
		return nil, err
	}

	return lease, nil
}

func validateLeaseScope(s, previous Scope, index int) error {
	if s.Level < Host || s.Level > Run || s.Name == "" ||
		index > 0 && (previous.Level > s.Level || previous.Level == s.Level && previous.Name >= s.Name) {
		return fmt.Errorf("invalid lock order")
	}

	return nil
}

func acquireLeaseFile(ctx context.Context, dir string, scope Scope) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	hash := sha256.Sum256([]byte(scope.Name))
	path := filepath.Join(dir, fmt.Sprintf("%d-%x.lock", scope.Level, hash))

	fd, err := syscall.Open(
		path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600,
	)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	if err := checkLeaseFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}

	if err := waitLeaseLock(ctx, fd); err != nil {
		_ = f.Close()
		return nil, err
	}

	return f, nil
}

func checkLeaseFile(file *os.File) error {
	held, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect ownership lock: %w", err)
	}

	stat, ok := held.Sys().(*syscall.Stat_t)
	if !ok || !held.Mode().IsRegular() || held.Mode().Perm()&0o077 != 0 ||
		stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() {
		return errors.New("ownership lock must be a private regular file owned by the caller")
	}

	current, err := os.Lstat(file.Name())
	if err != nil {
		return fmt.Errorf("inspect ownership lock path: %w", err)
	}

	if !os.SameFile(held, current) {
		return errors.New("ownership lock path changed")
	}

	return nil
}

func waitLeaseLock(ctx context.Context, fd int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}

		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
