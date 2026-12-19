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
	once  sync.Once
}

func (l *Lease) Files() []*os.File { return append([]*os.File(nil), l.files...) }

// Release is idempotent and must not run while an inheriting child is alive.
func (l *Lease) Release() {
	l.once.Do(func() {
		for _, v := range slices.Backward(l.files) {
			_ = syscall.Flock(int(v.Fd()), syscall.LOCK_UN)
			_ = v.Close()
		}
	})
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
	hash := sha256.Sum256([]byte(scope.Name))
	path := filepath.Join(dir, fmt.Sprintf("%d-%x.lock", scope.Level, hash))

	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	if err := waitLeaseLock(ctx, fd); err != nil {
		_ = f.Close()
		return nil, err
	}

	return f, nil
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
