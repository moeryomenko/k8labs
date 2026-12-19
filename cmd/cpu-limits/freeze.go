package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
)

func relativeToRoot(root, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}

	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path must be within data root")
	}

	return rel, nil
}

func openParent(root *os.File, relative string) (parent *os.File, leaf string, resultErr error) {
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) == 0 {
		return nil, "", errors.New("invalid path")
	}

	return walkParentDirectories(root, parts)
}

func walkParentDirectories(root *os.File, parts []string) (parent *os.File, leaf string, resultErr error) {
	fd, err := unix.Dup(int(root.Fd()))
	if err != nil {
		return nil, "", err
	}

	current := os.NewFile(uintptr(fd), "data-root")

	for _, part := range parts[:len(parts)-1] {
		if part == "" || part == "." || part == ".." {
			_ = current.Close()
			return nil, "", errors.New("invalid path")
		}

		fd, err = unix.Openat(int(current.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = current.Close()

		if err != nil {
			return nil, "", err
		}

		current = os.NewFile(uintptr(fd), part)
	}

	name := parts[len(parts)-1]
	if name == "" || name == "." || name == ".." {
		_ = current.Close()
		return nil, "", errors.New("invalid filename")
	}

	return current, name, nil
}

func openPilot(root *os.File, relative string) (*os.File, error) {
	parent, name, err := openParent(root, relative)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()

	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), name)

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("pilot input is not a regular file")
	}

	return f, nil
}

func writeFresh(root *os.File, relative string, data []byte) error {
	parent, name, err := openParent(root, relative)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()

	fd, err := unix.Openat(
		int(parent.Fd()),
		name,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC,
		0o600,
	)
	if err != nil {
		return err
	}

	f := os.NewFile(uintptr(fd), name)
	success := false

	defer func() {
		_ = f.Close()

		if !success {
			_ = unix.Unlinkat(int(parent.Fd()), name, 0)
		}
	}()

	n, err := f.Write(data)
	if err != nil {
		return err
	}

	if n != len(data) {
		return io.ErrShortWrite
	}

	if err := f.Sync(); err != nil {
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	success = true

	return nil
}

func openFreezeRoot(rootPath string) (string, *os.File, error) {
	root, err := filepath.Abs(rootPath)
	if err != nil {
		return "", nil, err
	}

	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, err
	}

	if resolved != root || root == "/" {
		return "", nil, errors.New("data root must not contain links")
	}

	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", nil, err
	}

	return root, os.NewFile(uintptr(fd), root), nil
}

func freezeCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet(freezeLabel, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	rootPath := f.String("data-root", "", "")
	blockPath := f.String("blocks", "pilot/blocks.csv", "")
	groupPath := f.String("cgroups", "pilot/cgroups.csv", "")

	outputPath := f.String("output", "policies.json", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *rootPath == "" {
		return errors.New("--data-root is required")
	}

	root, dir, err := openFreezeRoot(*rootPath)
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	blocks, err := relativeToRoot(root, *blockPath)
	if err != nil {
		return err
	}

	groups, err := relativeToRoot(root, *groupPath)
	if err != nil {
		return err
	}

	output, err := relativeToRoot(root, *outputPath)
	if err != nil {
		return err
	}

	return freezeRecordedInputs(out, dir, blocks, groups, output)
}

func freezeRecordedInputs(out io.Writer, dir *os.File, blocks, groups, output string) error {
	var result freeze.Calibration

	blockFile, readErr := openPilot(dir, blocks)

	var groupFile *os.File

	if readErr == nil {
		defer func() { _ = blockFile.Close() }()

		groupFile, readErr = openPilot(dir, groups)
	}

	if readErr == nil {
		defer func() { _ = groupFile.Close() }()

		result, readErr = freeze.CalibrateCPU(blockFile, groupFile)
	}

	if readErr != nil {
		result = freeze.FailedCalibration(readErr)
	}

	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')
	if err := writeFresh(dir, output, data); err != nil {
		return err
	}

	n, err := out.Write(data)
	if err != nil {
		return err
	}

	if n != len(data) {
		return io.ErrShortWrite
	}

	if result.Status != statusPASS {
		return errors.New("pilot calibration failed; policy is not eligible for admission")
	}

	return nil
}
