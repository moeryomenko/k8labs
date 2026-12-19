//go:build linux

package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// LinuxSystemSource reads only explicitly named files under a verified root.
// Identity and Verify must be fresh checks bound to an external writer fence.
type LinuxSystemSource struct {
	Root, StatPath, PressurePath, PreferredPath string
	ExpectedOwner                               ownership.Identity
	ExpectedBoot                                string
	Identity                                    func(context.Context) (ownership.Identity, string, error)
	Verify                                      func(context.Context, string) error
}

func (s LinuxSystemSource) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if invalidSystemSource(s) {
		return errors.New("invalid system scope")
	}

	resolved, err := filepath.EvalSymlinks(s.Root)
	if err != nil || resolved != s.Root {
		return errors.New("noncanonical system root")
	}

	if err := s.Verify(ctx, s.Root); err != nil {
		return err
	}

	owner, boot, err := s.Identity(ctx)
	if err != nil {
		return err
	}

	if err := s.ExpectedOwner.Match(owner); err != nil {
		return err
	}

	if boot != s.ExpectedBoot {
		return errors.New("system boot changed")
	}

	return nil
}

func invalidSystemSource(s LinuxSystemSource) bool {
	return s.Identity == nil || s.Verify == nil || s.ExpectedBoot == "" || !filepath.IsAbs(s.Root) ||
		filepath.Clean(s.Root) != s.Root
}

func systemRead(root int, path string, limit int64) ([]byte, error) {
	if invalidSystemPath(path) {
		return nil, errors.New("invalid system path")
	}

	fd, err := unix.Openat2(
		root,
		path,
		&unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, errors.New("system input is not regular")
	}

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(data)) > limit {
		return nil, errors.New("system input too large")
	}

	return data, nil
}

func invalidSystemPath(path string) bool {
	return path == "" || filepath.IsAbs(path) || filepath.Clean(path) != path || path == ".." ||
		strings.HasPrefix(path, "../")
}

func (s LinuxSystemSource) Snapshot(ctx context.Context) (SystemSnapshot, error) {
	var result SystemSnapshot
	if err := s.check(ctx); err != nil {
		return result, err
	}

	fd, opened, err := openSystemRoot(s.Root)
	if err != nil {
		return result, err
	}

	defer func() { _ = unix.Close(fd) }()

	if err := readSystemSnapshot(fd, s, &result); err != nil {
		return result, err
	}

	if err := s.check(ctx); err != nil {
		return result, err
	}

	if err := verifySystemRoot(s.Root, opened); err != nil {
		return result, err
	}

	return result, nil
}

func openSystemRoot(root string) (int, unix.Stat_t, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, unix.Stat_t{}, err
	}

	var opened, current unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, err
	}

	if err := unix.Lstat(root, &current); err != nil {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, errors.New("system root changed")
	}

	return fd, opened, nil
}

func readSystemSnapshot(fd int, s LinuxSystemSource, result *SystemSnapshot) error {
	stat, err := systemRead(fd, s.StatPath, 1<<20)
	if err != nil {
		return err
	}

	result.Stat, err = collector.ParseProcStat(bytes.NewReader(stat))
	if err != nil {
		return err
	}

	pressure, err := systemRead(fd, s.PressurePath, 65536)
	if err != nil {
		return err
	}

	psi, err := collector.ParsePressure(bytes.NewReader(pressure))
	if err != nil {
		return err
	}

	result.Pressure = psi.Some.Avg10

	if s.PreferredPath == "" {
		return nil
	}

	preferred, err := systemRead(fd, s.PreferredPath, 4096)
	if err != nil {
		return err
	}

	result.Preferred = strings.TrimSpace(string(preferred))
	result.PreferredSupported = true
	_, err = ParseCPUList(result.Preferred)

	return err
}

func verifySystemRoot(root string, opened unix.Stat_t) error {
	var current unix.Stat_t
	if err := unix.Lstat(root, &current); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New("system root changed during read")
	}

	return nil
}
