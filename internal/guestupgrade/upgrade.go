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
	archivepath "path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/cancelio"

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

func binariesFor(extension string) []string {
	switch extension {
	case kubeletName:
		return []string{kubeletName}
	case controlPlaneName:
		return []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubectl"}
	case criOLabel:
		return []string{"crio", "crictl", "pinns"}
	default:
		return nil
	}
}

func readLock(raw []byte) (lockDigest string, stages []stage, artifacts map[string]artifact, resultErr error) {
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
	if err := json.Unmarshal(canonical, &v); err != nil {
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

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}

	return copyVerifiedUpgradeInput(ctx, expected, f, before, out)
}

func copyVerifiedUpgradeInput(
	ctx context.Context,
	expected string,
	f *os.File,
	before os.FileInfo,
	out *os.File,
) error {
	var err error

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

	err = finishUpgradeCopy(f, err, before, out)
	if err == nil && expected != "" && hex.EncodeToString(h.Sum(nil)) != expected {
		err = errors.New("locked artifact digest mismatch")
	}

	return err
}

func finishUpgradeCopy(f *os.File, err error, before os.FileInfo, out *os.File) error {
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

		for _, name := range binariesFor(extension) {
			if filepath.ToSlash(rel) == "usr/bin/"+name {
				return nil
			}
		}

		return copyFile(ctx, p, filepath.Join(dest, rel), 0o600, "")
	})
}

func matches(name, binary, layout string) bool {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || archivepath.Clean(name) != name {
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

func extract(ctx context.Context, archive, dest, extension string) error {
	f, err := safeFile(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(cancelio.Reader(ctx, f))
	if err != nil {
		return err
	}

	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(io.LimitReader(cancelio.Reader(ctx, gz), 8<<30))

	remaining := map[string]bool{}
	for _, name := range binariesFor(extension) {
		remaining[name] = true
	}

	seen := map[string]bool{}
	if err := extractUpgradeArchive(ctx, dest, extension, tr, remaining, seen); err != nil {
		return err
	}

	for name := range remaining {
		if !seen[name] {
			return fmt.Errorf("missing archive binary %s", name)
		}
	}

	return nil
}

func extractUpgradeArchive(
	ctx context.Context,
	dest, extension string,
	tr *tar.Reader,
	remaining, seen map[string]bool,
) error {
	for {
		if err := ctx.Err(); err != nil {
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

			if err := extractUpgradeBinary(dest, tr, seen, h, name); err != nil {
				return err
			}

			seen[name] = true
		}
	}

	return nil
}

func extractUpgradeBinary(dest string, tr *tar.Reader, seen map[string]bool, h *tar.Header, name string) error {
	if seen[name] {
		return fmt.Errorf("duplicate binary %s", name)
	}

	if h.Size <= 0 || h.Size > 1<<30 {
		return fmt.Errorf("invalid binary size %s", name)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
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

	return nil
}

func hashFile(path string) (digest string, size int64, resultErr error) {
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

	selected, err := selectUpgradeStages(stages, version)
	if err != nil {
		return err
	}

	if err := validateBuildPaths(cacheRoot, repo, output); err != nil {
		return err
	}

	work, err := os.MkdirTemp(filepath.Dir(output), ".guest-upgrade-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(work) }()

	summaries, err := buildSelectedStages(ctx, selected, digest, cacheRoot, repo, work, items, run)
	if err != nil {
		return err
	}

	return publishUpgradeWork(ctx, work, output, digest, summaries)
}

func selectUpgradeStages(stages []stage, version string) ([]stage, error) {
	selected := []stage{}

	for _, s := range stages {
		if version == "" || s.Kubernetes == version {
			selected = append(selected, s)
		}
	}

	if len(selected) == 0 {
		return nil, errors.New("unsupported Kubernetes version for this upgrade")
	}

	return selected, nil
}

func validateBuildPaths(cacheRoot, repo, output string) error {
	if !filepath.IsAbs(cacheRoot) || !filepath.IsAbs(repo) || !filepath.IsAbs(output) {
		return errors.New("absolute paths required")
	}

	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return errors.New("refusing existing output")
	}

	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		return err
	}

	for _, directory := range []string{cacheRoot, repo, filepath.Dir(output)} {
		resolved, e := filepath.EvalSymlinks(directory)
		if e != nil || resolved != directory {
			return errors.New("linked or invalid build root")
		}
	}

	return nil
}

func buildSelectedStages(
	ctx context.Context,
	selected []stage,
	digest, cacheRoot, repo, work string,
	items map[string]artifact,
	run Runner,
) ([]map[string]any, error) {
	var summaries []map[string]any

	for _, s := range selected {
		summary, err := buildUpgradeStage(ctx, s, digest, cacheRoot, repo, work, items, run)
		if err != nil {
			return nil, err
		}

		summaries = append(summaries, summary)
	}

	return summaries, nil
}

func buildUpgradeStage(
	ctx context.Context,
	s stage,
	digest, cacheRoot, repo, work string,
	items map[string]artifact,
	run Runner,
) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ids, stageDir, inputs, err := prepareUpgradeStage(s, digest, cacheRoot, work, items)
	if err != nil {
		return nil, err
	}

	if err := stageUpgradeSources(ctx, s, ids, stageDir, inputs, digest, cacheRoot, repo, items); err != nil {
		return nil, err
	}

	images, err := buildUpgradeImages(ctx, repo, run, stageDir, inputs)
	if err != nil {
		return nil, err
	}

	if err := writeUpgradeStageManifest(stageDir, s, digest, ids, images); err != nil {
		return nil, err
	}

	if err := cleanUpgradeStage(stageDir, inputs); err != nil {
		return nil, err
	}

	return map[string]any{"kubernetes": s.Kubernetes, "cri_o": s.CRIO, "images": images}, nil
}

func prepareUpgradeStage(
	s stage,
	digest, cacheRoot, work string,
	items map[string]artifact,
) (ids map[string]string, stageDir, inputs string, resultErr error) {
	ids = map[string]string{kubeletName: s.Kubelet, controlPlaneName: s.Control, criOLabel: s.CRI}

	stageDir = filepath.Join(work, s.Kubernetes)
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return nil, "", "", err
	}

	inputs = filepath.Join(work, "inputs-"+s.Kubernetes)
	if err := os.Mkdir(inputs, 0o700); err != nil {
		return nil, "", "", err
	}

	var verify []cache.Artifact

	for _, name := range []string{kubeletName, controlPlaneName, criOLabel} {
		a, ok := items[ids[name]]
		if !ok {
			return nil, "", "", fmt.Errorf("unknown artifact %s", ids[name])
		}

		verify = append(verify, cache.Artifact{ID: a.ID, CachePath: a.Path, SHA256: a.SHA, URL: a.URL})
	}

	inv := cache.Inventory{Digest: digest, Artifacts: verify}
	if problems := inv.VerifyArtifacts(cacheRoot); len(problems) > 0 {
		return nil, "", "", fmt.Errorf("invalid upgrade cache: %s", strings.Join(problems, "; "))
	}

	return ids, stageDir, inputs, nil
}

func stageUpgradeSources(
	ctx context.Context,
	s stage,
	ids map[string]string,
	stageDir, inputs, digest, cacheRoot, repo string,
	items map[string]artifact,
) error {
	for _, name := range []string{kubeletName, controlPlaneName, criOLabel} {
		if err := stageUpgradeInput(ctx, name, ids[name], stageDir, inputs, digest, cacheRoot, repo, items); err != nil {
			return err
		}
	}

	return stageKubeletBinary(ctx, s, stageDir, inputs, items)
}

func stageUpgradeInput(
	ctx context.Context,
	name, id, stageDir, inputs, digest, cacheRoot, repo string,
	items map[string]artifact,
) error {
	a := items[id]

	src := filepath.Join(cacheRoot, "locks", digest, a.Path)
	if err := copyFile(ctx, src, filepath.Join(inputs, name), 0o600, a.SHA); err != nil {
		return err
	}

	return copyTemplate(ctx, filepath.Join(repo, "sysext", name), filepath.Join(stageDir, "sources", name), name)
}

func stageKubeletBinary(ctx context.Context, s stage, stageDir, inputs string, items map[string]artifact) error {
	kubelet := filepath.Join(stageDir, "sources", kubeletName, "usr", "bin", kubeletName)

	return copyFile(
		ctx,
		filepath.Join(inputs, kubeletName),
		kubelet,
		0o755,
		items[s.Kubelet].SHA,
	)
}

func writeUpgradeStageManifest(stageDir string, s stage, digest string, ids map[string]string, images []image) error {
	return jsonFile(filepath.Join(stageDir, "manifest.json"), map[string]any{
		"lock_sha256":     digest,
		"kubernetes":      s.Kubernetes,
		"cri_o":           s.CRIO,
		"input_artifacts": ids,
		"images":          images,
	})
}

func cleanUpgradeStage(stageDir, inputs string) error {
	if err := os.RemoveAll(filepath.Join(stageDir, "sources")); err != nil {
		return err
	}

	if err := os.RemoveAll(filepath.Join(stageDir, "builder")); err != nil {
		return err
	}

	return os.RemoveAll(inputs)
}

func publishUpgradeWork(ctx context.Context, work, output, digest string, summaries []map[string]any) error {
	if err := jsonFile(filepath.Join(work, "manifest.json"), map[string]any{"lock_sha256": digest, "stages": summaries}); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return unix.Renameat2(unix.AT_FDCWD, work, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE)
}

func buildUpgradeImages(ctx context.Context, repo string, run Runner, stageDir, inputs string) ([]image, error) {
	for _, name := range []string{controlPlaneName, criOLabel} {
		if err := extract(ctx, filepath.Join(inputs, name), filepath.Join(stageDir, "sources", name, "usr", "bin"), name); err != nil {
			return nil, err
		}
	}

	script := filepath.Join(stageDir, "builder", "extensions", "build.sh")
	if err := copyFile(ctx, filepath.Join(repo, "extensions", "build.sh"), script, 0o600, ""); err != nil {
		return nil, err
	}

	images := []image{}

	if err := os.Mkdir(filepath.Join(stageDir, "images"), 0o700); err != nil {
		return nil, err
	}

	for _, name := range []string{kubeletName, controlPlaneName, criOLabel} {
		result := filepath.Join(stageDir, "builder", "extensions", "release", name+".raw")
		if err := run(ctx, script, repo, filepath.Join(stageDir, "sources", name), name); err != nil {
			return nil, err
		}

		sum, size, e := hashFile(result)
		if e != nil {
			return nil, e
		}

		dest := filepath.Join(stageDir, "images", name+".raw")
		if err := os.Rename(result, dest); err != nil {
			return nil, err
		}

		images = append(images, image{Name: name, Path: "images/" + name + ".raw", SHA: sum, Size: size})
	}

	return images, nil
}

// Names provides stable build order for callers and reports.
func Names() []string {
	names := []string{kubeletName, controlPlaneName, criOLabel}
	sort.Strings(names)

	return names
}
