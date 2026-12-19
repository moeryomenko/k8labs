package cache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// lockStore serializes cooperating population and pruning; read-only callers
// never create a lease. Root is opened as a directory and the lease cannot be
// a symlink or a hard-linked alias.
func lockStore(ctx context.Context, root string, create bool) (*os.File, error) {
	dir, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()

	flags := syscall.O_CLOEXEC | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_RDONLY
	if create {
		flags = syscall.O_CLOEXEC | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_RDWR | syscall.O_CREAT
	}

	fd, err := syscall.Openat(int(dir.Fd()), ".populate.lock", flags, 0o600)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), "cache lease")

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || st.Nlink != 1 {
		_ = f.Close()
		return nil, fmt.Errorf("invalid cache lease file")
	}

	return waitForStoreLock(ctx, fd, f)
}

func waitForStoreLock(ctx context.Context, fd int, f *os.File) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}

		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, err
		}

		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}

			_ = f.Close()

			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func rejectLinks(root *os.Root, name string) error {
	parts := strings.Split(filepath.ToSlash(name), "/")
	prefix := ""

	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid cache path %q", name)
		}

		if prefix == "" {
			prefix = part
		} else {
			prefix += "/" + part
		}

		st, err := root.Lstat(prefix)
		if err != nil {
			return err
		}

		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in cache path %s", prefix)
		}
	}

	return nil
}

func rejectGenerationLinks(root, digest string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()

	return rejectLinks(r, filepath.Join("locks", digest))
}

func checkLocksDirectory(root string) error {
	st, err := os.Lstat(filepath.Join(root, "locks"))
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return err
	}

	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cache locks is not a real directory")
	}

	return nil
}

func requireRegular(root *os.Root, name string) error {
	if err := rejectLinks(root, name); err != nil {
		return err
	}

	st, err := root.Lstat(name)
	if err != nil {
		return err
	}

	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not regular", name)
	}

	return nil
}
