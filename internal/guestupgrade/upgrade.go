// Package guestupgrade stages locked Kubernetes upgrade sysext inputs.
package guestupgrade

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type artifact struct {
	ID   string `json:"id"`
	Path string `json:"cache_path"`
	SHA  string `json:"sha256"`
	URL  string `json:"url"`
}
type stage struct {
	Kubernetes string `json:"kubernetes"`
	CRIO       string `json:"cri_o"`
	Kubelet    string `json:"kubelet_artifact"`
	Control    string `json:"control_plane_artifact"`
	CRI        string `json:"cri_o_artifact"`
}
type image struct {
	Name string `json:"name"`
	Path string `json:"path"`
	SHA  string `json:"sha256"`
	Size int64  `json:"size_bytes"`
}
type Runner func(context.Context, string, string, string, string) error

var binaries = map[string][]string{"kubelet": {"kubelet"}, "kubernetes-cp": {"kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubectl"}, "cri-o": {"crio", "crictl", "pinns"}}
var order = []string{"kubelet", "kubernetes-cp", "cri-o"}

func readLock(raw []byte) (string, []stage, map[string]artifact, error) {
	if err := lockfile.Validate(raw); err != nil {
		return "", nil, nil, err
	}
	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return "", nil, nil, err
	}
	var v struct {
		Artifacts []artifact `json:"artifacts"`
		Guest     []artifact `json:"guest_upgrade_artifacts"`
		Matrix    []stage    `json:"kubernetes_upgrade_matrix"`
	}
	if err = json.Unmarshal(canonical, &v); err != nil {
		return "", nil, nil, err
	}
	byID := map[string]artifact{}
	for _, a := range append(v.Artifacts, v.Guest...) {
		byID[a.ID] = a
	}
	digest, err := lockfile.Digest(raw)
	return digest, v.Matrix, byID, err
}
func safeFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("input must be regular")
	}
	return f, nil
}
func copyFile(ctx context.Context, src, dst string, mode os.FileMode, expected string) error {
	f, err := safeFile(src)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		return err
	}
	if expected != "" && before.Size() == 0 {
		return errors.New("locked artifact is empty")
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	h := sha256.New()
	buf := make([]byte, 128*1024)
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		n, e := f.Read(buf)
		if n > 0 {
			if _, err = io.MultiWriter(out, h).Write(buf[:n]); err != nil {
				break
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			err = e
			break
		}
	}
	if err == nil {
		err = out.Sync()
	}
	ce := out.Close()
	if err == nil {
		err = ce
	}
	after, e := f.Stat()
	if err == nil && (e != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime())) {
		err = errors.New("input changed while copied")
	}
	if err == nil && expected != "" && hex.EncodeToString(h.Sum(nil)) != expected {
		err = errors.New("locked artifact digest mismatch")
	}
	return err
}
func copyTemplate(ctx context.Context, source, dest, extension string) error {
	return filepath.WalkDir(source, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dest, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return errors.New("nonregular sysext template")
		}
		for _, name := range binaries[extension] {
			if filepath.ToSlash(rel) == "usr/bin/"+name {
				return nil
			}
		}
		return copyFile(ctx, p, filepath.Join(dest, rel), 0o600, "")
	})
}
func matches(name, binary, layout string) bool {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return false
		}
	}
	if layout == criOLabel {
		return strings.HasSuffix(name, "/bin/"+binary)
	}
	return name == "kubernetes/server/bin/"+binary || name == "server/bin/"+binary || name == "bin/"+binary
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(b)
}

func extract(ctx context.Context, archive, dest, extension string) error {
	f, err := safeFile(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(contextReader{ctx: ctx, reader: f})
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(io.LimitReader(contextReader{ctx: ctx, reader: gz}, 8<<30))
	remaining := map[string]bool{}
	for _, name := range binaries[extension] {
		remaining[name] = true
	}
	seen := map[string]bool{}
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		for name := range remaining {
			if !matches(h.Name, name, extension) {
				continue
			}
			if seen[name] {
				return fmt.Errorf("duplicate binary %s", name)
			}
			if h.Size <= 0 || h.Size > 1<<30 {
				return fmt.Errorf("invalid binary size %s", name)
			}
			if err = os.MkdirAll(dest, 0700); err != nil {
				return err
			}
			out, e := os.OpenFile(filepath.Join(dest, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
			if e != nil {
				return e
			}
			n, e := io.CopyN(out, tr, h.Size)
			ce := out.Close()
			if e == nil {
				e = ce
			}
			if e != nil || n != h.Size {
				return errors.New("archive binary truncated")
			}
			seen[name] = true
		}
	}
	for name := range remaining {
		if !seen[name] {
			return fmt.Errorf("missing archive binary %s", name)
		}
	}
	return nil
}
func hashFile(path string) (string, int64, error) {
	f, err := safeFile(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	i, err := f.Stat()
	if err != nil || i.Size() == 0 {
		return "", 0, errors.New("empty image")
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), i.Size(), nil
}
func jsonFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Build publishes only after every selected stage completes successfully.
// The runner is injected; the caller owns any external build effects.
func Build(ctx context.Context, raw []byte, cacheRoot, repo, output, version string, run Runner) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("build deadline required")
	}
	if run == nil {
		return errors.New("missing build runner")
	}
	digest, stages, items, err := readLock(raw)
	if err != nil {
		return err
	}
	selected := []stage{}
	for _, s := range stages {
		if version == "" || s.Kubernetes == version {
			selected = append(selected, s)
		}
	}
	if len(selected) == 0 {
		return errors.New("unsupported Kubernetes version for this upgrade")
	}
	if !filepath.IsAbs(cacheRoot) || !filepath.IsAbs(repo) || !filepath.IsAbs(output) {
		return errors.New("absolute paths required")
	}
	if _, err = os.Lstat(output); !os.IsNotExist(err) {
		return errors.New("refusing existing output")
	}
	if err = os.MkdirAll(filepath.Dir(output), 0700); err != nil {
		return err
	}
	for _, directory := range []string{cacheRoot, repo, filepath.Dir(output)} {
		resolved, e := filepath.EvalSymlinks(directory)
		if e != nil || resolved != directory {
			return errors.New("linked or invalid build root")
		}
	}
	work, err := os.MkdirTemp(filepath.Dir(output), ".guest-upgrade-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	var summaries []map[string]any
	for _, s := range selected {
		if err = ctx.Err(); err != nil {
			return err
		}
		ids := map[string]string{kubeletName: s.Kubelet, controlPlaneName: s.Control, criOLabel: s.CRI}
		stageDir := filepath.Join(work, s.Kubernetes)
		if err = os.Mkdir(stageDir, 0700); err != nil {
			return err
		}
		inputs := filepath.Join(work, "inputs-"+s.Kubernetes)
		if err = os.Mkdir(inputs, 0700); err != nil {
			return err
		}
		var verify []cache.Artifact
		for _, name := range order {
			a, ok := items[ids[name]]
			if !ok {
				return fmt.Errorf("unknown artifact %s", ids[name])
			}
			verify = append(verify, cache.Artifact{ID: a.ID, CachePath: a.Path, SHA256: a.SHA, URL: a.URL})
		}
		inv := cache.Inventory{Digest: digest, Artifacts: verify}
		if problems := inv.VerifyArtifacts(cacheRoot); len(problems) > 0 {
			return fmt.Errorf("invalid upgrade cache: %s", strings.Join(problems, "; "))
		}
		for _, name := range order {
			a := items[ids[name]]
			src := filepath.Join(cacheRoot, "locks", digest, a.Path)
			if err = copyFile(ctx, src, filepath.Join(inputs, name), 0600, a.SHA); err != nil {
				return err
			}
			if err = copyTemplate(ctx, filepath.Join(repo, "sysext", name), filepath.Join(stageDir, "sources", name), name); err != nil {
				return err
			}
		}
		kubelet := filepath.Join(stageDir, "sources/kubelet/usr/bin/kubelet")
		if err = copyFile(ctx, filepath.Join(inputs, "kubelet"), kubelet, 0755, items[s.Kubelet].SHA); err != nil {
			return err
		}
		for _, name := range []string{controlPlaneName, criOLabel} {
			if err = extract(ctx, filepath.Join(inputs, name), filepath.Join(stageDir, "sources", name, "usr/bin"), name); err != nil {
				return err
			}
		}
		script := filepath.Join(stageDir, "builder", "extensions", "build.sh")
		if err = copyFile(ctx, filepath.Join(repo, "extensions/build.sh"), script, 0600, ""); err != nil {
			return err
		}
		images := []image{}
		if err = os.Mkdir(filepath.Join(stageDir, "images"), 0700); err != nil {
			return err
		}
		for _, name := range order {
			result := filepath.Join(stageDir, "builder", "extensions", "release", name+".raw")
			if err = run(ctx, script, repo, filepath.Join(stageDir, "sources", name), name); err != nil {
				return err
			}
			sum, size, e := hashFile(result)
			if e != nil {
				return e
			}
			dest := filepath.Join(stageDir, "images", name+".raw")
			if err = os.Rename(result, dest); err != nil {
				return err
			}
			images = append(images, image{Name: name, Path: "images/" + name + ".raw", SHA: sum, Size: size})
		}
		if err = jsonFile(filepath.Join(stageDir, "manifest.json"), map[string]any{"lock_sha256": digest, "kubernetes": s.Kubernetes, "cri_o": s.CRIO, "input_artifacts": ids, "images": images}); err != nil {
			return err
		}
		if err = os.RemoveAll(filepath.Join(stageDir, "sources")); err != nil {
			return err
		}
		if err = os.RemoveAll(filepath.Join(stageDir, "builder")); err != nil {
			return err
		}
		if err = os.RemoveAll(inputs); err != nil {
			return err
		}
		summaries = append(summaries, map[string]any{"kubernetes": s.Kubernetes, "cri_o": s.CRIO, "images": images})
	}
	if err = jsonFile(filepath.Join(work, "manifest.json"), map[string]any{"lock_sha256": digest, "stages": summaries}); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = unix.Renameat2(unix.AT_FDCWD, work, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return nil
}

// Names provides stable build order for callers and reports.
func Names() []string { names := append([]string(nil), order...); sort.Strings(names); return names }
