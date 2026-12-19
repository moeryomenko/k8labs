// Package evidencefile reads bounded, regular offline evidence files.
package evidencefile

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Read rejects final-component links, nonregular files and oversized inputs.
// A nonblocking open prevents FIFOs from hanging the caller.
func Read(path string, limit int64) ([]byte, error) {
	if limit < 1 || limit == math.MaxInt64 {
		return nil, errors.New("invalid evidence size limit")
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	return readFD(fd, path, limit)
}

// ReadBeneath reads a clean relative path below root without following any
// symlink component. It does not establish that the root itself is trusted.
func ReadBeneath(root, relative string, limit int64) (data []byte, result error) {
	if limit < 1 || limit == math.MaxInt64 || !filepath.IsLocal(relative) || relative == "." ||
		filepath.Clean(relative) != relative {
		return nil, errors.New("invalid evidence path or limit")
	}

	rootFD, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	defer func() { result = errors.Join(result, unix.Close(rootFD)) }()

	fd, err := unix.Openat2(
		rootFD,
		relative,
		&unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return nil, err
	}

	return readFD(fd, relative, limit)
}

func readFD(fd int, path string, limit int64) ([]byte, error) {
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, errors.New("evidence is not a regular file")
	}

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(raw)) > limit {
		return nil, errors.New("evidence exceeds size limit")
	}

	return raw, nil
}
