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
	if _, err = io.Copy(hash, io.LimitReader(contextReader{ctx: ctx, reader: f}, (1<<30)+1)); err != nil {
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
	process := func(write bool) (string, error) {
		if _, e := f.Seek(0, io.SeekStart); e != nil {
			return "", e
		}
		gz, e := gzip.NewReader(contextReader{ctx: ctx, reader: f})
		if e != nil {
			return "", e
		}
		defer func() { _ = gz.Close() }()
		tr := tar.NewReader(io.LimitReader(gz, 1<<30))
		top := ""
		seen := map[string]bool{}
		rootDirectory := false
		count := 0
		var total int64
		for {
			if e = ctx.Err(); e != nil {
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
			count++
			if count > 100000 {
				return "", errors.New("too many archive entries")
			}
			name := strings.TrimSuffix(h.Name, "/")
			if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
				return "", errors.New("unsafe archive path")
			}
			component := strings.SplitN(name, "/", 2)[0]
			if top == "" {
				top = component
			} else if top != component {
				return "", errors.New("archive must contain one source root")
			}
			if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
				return "", fmt.Errorf("unsupported archive member %q type %d", name, h.Typeflag)
			}
			if seen[name] {
				return "", errors.New("duplicate archive path")
			}
			seen[name] = true
			if name == top && h.Typeflag != tar.TypeDir {
				return "", errors.New("archive root must be a directory")
			}
			if name == top && h.Typeflag == tar.TypeDir || strings.Contains(name, "/") {
				rootDirectory = true
			}
			if h.Size < 0 || h.Size > 1<<30 || total > (1<<30)-h.Size {
				return "", errors.New("archive content too large")
			}
			total += h.Size
			if !write {
				continue
			}
			if h.Typeflag == tar.TypeDir {
				if e = root.MkdirAll(name, 0700); e != nil {
					return "", e
				}
				continue
			}
			if e = root.MkdirAll(path.Dir(name), 0700); e != nil {
				return "", e
			}
			out, e := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if e != nil {
				return "", e
			}
			n, e := io.CopyN(out, tr, h.Size)
			ce := out.Close()
			if e == nil {
				e = ce
			}
			if e != nil || n != h.Size {
				return "", errors.New("archive member truncated")
			}
		}
		if count == 0 || top == "" || !rootDirectory {
			return "", errors.New("empty archive")
		}
		return top, nil
	}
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
	if _, err = io.Copy(hash, io.LimitReader(contextReader{ctx: ctx, reader: f}, (1<<30)+1)); err != nil || hex.EncodeToString(hash.Sum(nil)) != expected {
		return "", errors.New("archive changed during extraction")
	}
	info, err = root.Lstat(top)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("archive root is not a directory")
	}
	return filepath.Join(destination, top), nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
