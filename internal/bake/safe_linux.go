//go:build linux

package bake

import (
	"errors"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openRegular rejects links and never blocks on a FIFO. Callers must still
// hold the workspace lease while inspecting and using the opened file.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}

	f := os.NewFile(uintptr(fd), path)

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || st.Nlink != 1 {
		_ = f.Close()
		return nil, nil, errors.New("file is not an unlinked regular file")
	}

	return f, info, nil
}

func unchanged(f *os.File, before os.FileInfo, path string) error {
	after, err := f.Stat()
	if err != nil {
		return err
	}

	current, err := os.Lstat(path)
	if err != nil {
		return err
	}

	a, aok := before.Sys().(*syscall.Stat_t)
	b, bok := after.Sys().(*syscall.Stat_t)

	c, cok := current.Sys().(*syscall.Stat_t)
	if identityChanged(before, after, current, aok, bok, cok) || a.Ctim != b.Ctim || b.Ctim != c.Ctim || b.Nlink != 1 ||
		c.Nlink != 1 {
		return errors.New("file changed while reading")
	}

	return nil
}

func identityChanged(before, after, current os.FileInfo, aok, bok, cok bool) bool {
	return !aok || !bok || !cok || !os.SameFile(before, after) || !os.SameFile(after, current) ||
		before.Size() != after.Size() ||
		after.Size() != current.Size() ||
		!before.ModTime().Equal(after.ModTime()) ||
		!after.ModTime().Equal(current.ModTime())
}

func readSmall(path string, limit int64) ([]byte, error) {
	f, info, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(raw)) > limit {
		return nil, errors.New("file too large")
	}

	if err := unchanged(f, info, path); err != nil {
		return nil, err
	}

	return raw, nil
}
