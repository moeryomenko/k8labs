package bootstrap

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/cancelio"
)

// Extract verifies the independently supplied digest, then extracts only
// regular files and directories into an existing empty private destination.
func Extract(ctx context.Context, archive, destination, expected string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	decoded, err := hex.DecodeString(expected)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != expected {
		return "", errors.New("invalid archive digest")
	}
	fd, err := unix.Open(archive, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), archive)
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return "", errors.New("archive is not regular")
	}
	if before.Size() > 1<<30 {
		return "", errors.New("archive too large")
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, io.LimitReader(cancelio.Reader(ctx, f), (1<<30)+1)); err != nil {
		return "", err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return "", errors.New("archive digest mismatch")
	}
	info, err := os.Lstat(destination)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("destination must be a real directory")
	}
	entries, err := os.ReadDir(destination)
	if err != nil || len(entries) != 0 {
		return "", errors.New("destination must be empty")
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	process := func(write bool) (string, error) { return processArchive(ctx, f, root, write) }
	top, err := process(false)
	if err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return "", errors.New("archive changed during validation")
	}
	actual, err := process(true)
	if err != nil {
		return "", err
	}
	after, err = f.Stat()
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || actual != top {
		return "", errors.New("archive changed during extraction")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	hash.Reset()
	if _, err = io.Copy(hash, io.LimitReader(cancelio.Reader(ctx, f), (1<<30)+1)); err != nil || hex.EncodeToString(hash.Sum(nil)) != expected {
		return "", errors.New("archive changed during extraction")
	}
	info, err = root.Lstat(top)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("archive root is not a directory")
	}
	return filepath.Join(destination, top), nil
}

func processArchive(ctx context.Context, f *os.File, root *os.Root, write bool) (string, error) {
	if _, e := f.Seek(0, io.SeekStart); e != nil {
		return "", e
	}
	gz, e := gzip.NewReader(cancelio.Reader(ctx, f))
	if e != nil {
		return "", e
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(io.LimitReader(gz, 1<<30))
	state := archiveState{seen: map[string]bool{}}
	for {
		if e := ctx.Err(); e != nil {
			return "", e
		}
		h, e := tr.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return "", e
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, err := state.accept(h)
		if err != nil {
			return "", err
		}
		if !write {
			continue
		}
		if err := writeArchiveMember(root, tr, h, name); err != nil {
			return "", err
		}
	}
	if state.count == 0 || state.top == "" || !state.rootDirectory {
		return "", errors.New("empty archive")
	}
	return state.top, nil
}

type archiveState struct {
	top           string
	seen          map[string]bool
	rootDirectory bool
	count         int
	total         int64
}

func (s *archiveState) accept(h *tar.Header) (string, error) {
	s.count++
	if s.count > 100000 {
		return "", errors.New("too many archive entries")
	}
	name := strings.TrimSuffix(h.Name, "/")
	if err := validateArchivePath(name); err != nil {
		return "", err
	}
	component := strings.SplitN(name, "/", 2)[0]
	if s.top == "" {
		s.top = component
	} else if s.top != component {
		return "", errors.New("archive must contain one source root")
	}
	if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
		return "", fmt.Errorf("unsupported archive member %q type %d", name, h.Typeflag)
	}
	if s.seen[name] {
		return "", errors.New("duplicate archive path")
	}
	s.seen[name] = true
	if name == s.top && h.Typeflag != tar.TypeDir {
		return "", errors.New("archive root must be a directory")
	}
	if name == s.top && h.Typeflag == tar.TypeDir || strings.Contains(name, "/") {
		s.rootDirectory = true
	}
	if h.Size < 0 || h.Size > 1<<30 || s.total > (1<<30)-h.Size {
		return "", errors.New("archive content too large")
	}
	s.total += h.Size
	return name, nil
}

func validateArchivePath(name string) error {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return errors.New("unsafe archive path")
	}
	return nil
}

func writeArchiveMember(root *os.Root, tr *tar.Reader, h *tar.Header, name string) error {
	if h.Typeflag == tar.TypeDir {
		return root.MkdirAll(name, 0o700)
	}
	if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
		return err
	}
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.CopyN(out, tr, h.Size)
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil || n != h.Size {
		return errors.New("archive member truncated")
	}
	return nil
}
