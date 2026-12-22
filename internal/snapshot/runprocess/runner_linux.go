//go:build linux

// Package runprocess binds snapshot commands to bounded host processes.
package runprocess

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

type Runner struct {
	Env []string
}

func (r Runner) Run(ctx context.Context, spec create.CommandSpec, options create.ExecOptions) (string, error) {
	if options.Timeout == 0 {
		options.Timeout = 2 * time.Minute
	}

	if options.Timeout < 0 {
		return "", errors.New("invalid snapshot command timeout")
	}

	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()

	program := spec.Program
	switch program {
	case "sh":
		program = "/usr/bin/sh"
	case "cp":
		program = "/usr/bin/cp"
	}

	result, err := execx.Run(ctx, execx.Request{
		Path: program, Args: spec.Args, Env: r.Env, OutputLimit: 16 << 20,
	})
	if err != nil && len(result.Stderr) > 0 {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(result.Stderr)))
	}

	return string(result.Stdout), err
}

func (Runner) CopyReflink(ctx context.Context, source, destination string) (mode create.CopyMode, result error) {
	if err := checkCopyRequest(ctx, source, destination); err != nil {
		return "", err
	}

	input, err := openDisk(source, unix.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer func() { result = errors.Join(result, input.Close()) }()

	info, err := input.Stat()
	if err != nil {
		return "", err
	}

	if !info.Mode().IsRegular() {
		return "", errors.New("disk copy requires a regular input")
	}

	output, err := openDisk(destination, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return "", err
	}
	defer func() {
		result = errors.Join(result, output.Close())
		if result != nil {
			result = errors.Join(result, os.Remove(destination))
		}
	}()

	return copyStableDisk(ctx, input, output, info)
}

func copyStableDisk(ctx context.Context, input, output *os.File, info os.FileInfo) (create.CopyMode, error) {
	mode, err := copyDisk(ctx, input, output)
	if err != nil {
		return "", err
	}

	after, err := input.Stat()
	if err != nil {
		return "", err
	}

	if !info.ModTime().Equal(after.ModTime()) || info.Size() != after.Size() {
		return "", errors.New("disk changed during capture")
	}

	return mode, output.Sync()
}

func checkCopyRequest(ctx context.Context, source, destination string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("disk copy requires a deadline")
	}

	if !absoluteFile(source) || !absoluteFile(destination) {
		return errors.New("disk copy requires canonical absolute paths")
	}

	return ctx.Err()
}

func absoluteFile(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func openDisk(path string, flags int) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC | unix.O_NONBLOCK), // #nosec G115 -- flags are defined by this package.
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		Mode:    diskMode(flags),
	})
	if err != nil {
		return nil, fmt.Errorf("open disk %s: %w", path, err)
	}

	return os.NewFile(uintptr(fd), path), nil
}

func diskMode(flags int) uint64 {
	if flags&unix.O_CREAT != 0 {
		return 0o600
	}

	return 0
}

func copyDisk(ctx context.Context, input, output *os.File) (create.CopyMode, error) {
	err := unix.IoctlFileClone(int(output.Fd()), int(input.Fd())) // #nosec G115 -- descriptors originate from openat2.
	switch {
	case err == nil:
		return create.CopyModeReflink, ctx.Err()
	case errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENOTTY), errors.Is(err, unix.EINVAL),
		errors.Is(err, unix.EOPNOTSUPP):
		return create.CopyModeFull, copySparse(ctx, input, output)
	default:
		return "", err
	}
}

func copySparse(ctx context.Context, input, output *os.File) error {
	buffer := make([]byte, 1<<20)
	zeros := make([]byte, len(buffer))

	var length int64

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		n, readErr := input.Read(buffer)

		length += int64(n)
		if err := writeBlock(output, buffer[:n], zeros[:n]); err != nil {
			return err
		}

		if errors.Is(readErr, io.EOF) {
			return output.Truncate(length)
		}

		if readErr != nil {
			return readErr
		}
	}
}

func writeBlock(output *os.File, data, zeros []byte) error {
	if bytes.Equal(data, zeros) {
		_, err := output.Seek(int64(len(data)), io.SeekCurrent)
		return err
	}

	_, err := output.Write(data)

	return err
}
