package bake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Workspace struct {
	path string
	plan Plan
}

func (w Workspace) Path() string { return w.path }
func tempContained(path string) error {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return err
	}

	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}

	rel, err := filepath.Rel(tmp, actual)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("workspace must be a dedicated temporary directory")
	}

	return nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	return f.Sync()
}

func createJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		return err
	}

	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return syncDir(filepath.Dir(path))
}

// Stage copies captured inputs into a new private directory under tempRoot. It
// never writes to the source tree. Partial staging is retained for inspection.
func Stage(ctx context.Context, p Plan, tempRoot string) (Workspace, error) {
	var zero Workspace
	if err := p.validate(); err != nil {
		return zero, err
	}

	if !filepath.IsAbs(tempRoot) {
		return zero, errors.New("absolute temporary root required")
	}

	if filepath.Clean(tempRoot) != tempRoot {
		return zero, errors.New("unclean temporary root")
	}

	if err := checkComponents("/", strings.TrimPrefix(tempRoot, "/")); err != nil {
		return zero, err
	}

	dir, dirErr := validateWorkspaceLocation(p, tempRoot)
	if dirErr != nil {
		return zero, dirErr
	}

	if err := tempContained(dir); err != nil {
		return zero, err
	}

	if rel, e := filepath.Rel(p.source, dir); e == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return zero, errors.New("workspace overlaps source")
	}

	return populateWorkspace(ctx, p, dir)
}

func validateWorkspaceLocation(p Plan, tempRoot string) (string, error) {
	canonical, err := filepath.EvalSymlinks(tempRoot)
	if err != nil {
		return "", err
	}

	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(tmp, canonical)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("temporary root is outside temp directory")
	}

	sourceRel, e := filepath.Rel(p.source, canonical)
	if e == nil && sourceRel != ".." && !strings.HasPrefix(sourceRel, ".."+string(os.PathSeparator)) {
		return "", errors.New("temporary root overlaps source")
	}

	dir, err := os.MkdirTemp(canonical, "k8labs-bake-")
	if err != nil {
		return "", err
	}

	return dir, nil
}

func populateWorkspace(ctx context.Context, p Plan, dir string) (Workspace, error) {
	var zero Workspace
	if err := createJSON(filepath.Join(dir, ".stage-intent.json"), struct {
		Plan string `json:"plan"`
	}{p.ID}); err != nil {
		return zero, err
	}

	for _, name := range []string{"build", packerName, extensionsLabel, "scripts"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return zero, err
		}
	}

	for _, item := range p.Files {
		if err := stageWorkspaceInput(ctx, p, dir, item); err != nil {
			return zero, err
		}
	}

	if err := createJSON(filepath.Join(dir, ".staged.json"), struct {
		Plan string `json:"plan"`
	}{p.ID}); err != nil {
		return zero, err
	}

	return Workspace{path: dir, plan: p}, nil
}

func stageWorkspaceInput(ctx context.Context, p Plan, dir string, item File) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !validRelative(filepath.FromSlash(item.Path)) {
		return errors.New("invalid staged path")
	}

	if err := checkComponents(p.source, item.Path); err != nil {
		return err
	}

	src, srcInfo, err := openRegular(filepath.Join(p.source, filepath.FromSlash(item.Path)))
	if err != nil {
		return err
	}

	dstPath := filepath.Join(dir, filepath.FromSlash(item.Path))
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return errors.Join(err, src.Close())
	}

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|srcInfo.Mode().Perm()&0o100)
	if err != nil {
		return errors.Join(err, src.Close())
	}

	_, err = copyContext(ctx, dst, src)
	if err == nil {
		err = unchanged(src, srcInfo, filepath.Join(p.source, filepath.FromSlash(item.Path)))
	}

	err = errors.Join(err, src.Close())

	return finishWorkspaceInput(ctx, item, err, dstPath, dst)
}

func finishWorkspaceInput(ctx context.Context, item File, err error, dstPath string, dst *os.File) error {
	if err == nil {
		err = dst.Sync()
	}

	closeErr := dst.Close()
	if err == nil {
		err = closeErr
	}

	if err != nil {
		return err
	}

	hash, err := fileHash(ctx, dstPath)
	if err != nil || hash != item.SHA256 {
		return errors.New("staged input changed")
	}

	if err := syncDir(filepath.Dir(dstPath)); err != nil {
		return err
	}

	return nil
}

// OpenWorkspace checks the staged marker and every captured input before reuse.
func OpenWorkspace(ctx context.Context, path string, p Plan) (Workspace, error) {
	var zero Workspace
	if err := p.validate(); err != nil {
		return zero, err
	}

	if !filepath.IsAbs(path) {
		return zero, errors.New("absolute workspace required")
	}

	if filepath.Clean(path) != path {
		return zero, errors.New("unclean workspace path")
	}

	if err := checkComponents("/", strings.TrimPrefix(path, "/")); err != nil {
		return zero, err
	}

	if err := validateWorkspaceRoot(path, p); err != nil {
		return zero, err
	}

	for _, item := range p.Files {
		if err := checkComponents(path, item.Path); err != nil {
			return zero, err
		}

		hash, e := fileHash(ctx, filepath.Join(path, filepath.FromSlash(item.Path)))
		if e != nil || hash != item.SHA256 {
			return zero, errors.New("workspace input drift")
		}
	}

	return Workspace{path: path, plan: p}, nil
}

func validateWorkspaceRoot(path string, p Plan) error {
	if err := tempContained(path); err != nil {
		return err
	}

	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("workspace is not private")
	}

	b, err := readSmall(filepath.Join(path, ".staged.json"), 4096)
	if err != nil {
		return err
	}

	var marker struct {
		Plan string `json:"plan"`
	}
	if json.Unmarshal(b, &marker) != nil || marker.Plan != p.ID {
		return errors.New("workspace plan mismatch")
	}

	canonical, err := json.Marshal(marker)
	if err != nil || !bytes.Equal(canonical, b) {
		return errors.New("invalid workspace marker")
	}

	return nil
}

func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	var total int64

	buf := make([]byte, 128*1024)

	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}

		n, e := src.Read(buf)
		if n > 0 {
			written, err := dst.Write(buf[:n])

			total += int64(written)
			if err != nil {
				return total, err
			}

			if written != n {
				return total, io.ErrShortWrite
			}
		}

		if e == io.EOF {
			return total, nil
		}

		if e != nil {
			return total, e
		}
	}
}
