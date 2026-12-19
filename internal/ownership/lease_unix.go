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
	for i, s := range scopes {
		if s.Level < Host || s.Level > Run || s.Name == "" ||
			i > 0 && (previous.Level > s.Level || previous.Level == s.Level && previous.Name >= s.Name) {
			lease.Release()
			return nil, fmt.Errorf("invalid lock order")
		}
		previous = s
		hash := sha256.Sum256([]byte(s.Name))
		path := filepath.Join(dir, fmt.Sprintf("%d-%x.lock", s.Level, hash))
		fd, e := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
		if e != nil {
			lease.Release()
			return nil, e
		}
		f := os.NewFile(uintptr(fd), path)
		for {
			if e = ctx.Err(); e != nil {
				_ = f.Close()
				lease.Release()
				return nil, e
			}
			e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
			if e == nil {
				break
			}
			if !errors.Is(e, syscall.EWOULDBLOCK) && !errors.Is(e, syscall.EAGAIN) {
				_ = f.Close()
				lease.Release()
				return nil, e
			}
			timer := time.NewTimer(20 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				_ = f.Close()
				lease.Release()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		lease.files = append(lease.files, f)
	}
	return lease, nil
}
