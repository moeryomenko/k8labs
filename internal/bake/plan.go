// Package bake stages image builds in isolated temporary workspaces.
package bake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// SourceSHA256 must come from an independently approved input, such as the
// pinned cloud_image_checksum in packer/vars.pkrvars.hcl.
type (
	Options struct{ BakeImage, ImageID, VarFile, Only, SourceSHA256, RawSHA256, FirmwareSHA256, CIDATASHA256 string }
	Plan    struct {
		Version int    `json:"version"`
		Image   string `json:"image"`
		ImageID string `json:"image_id"`
		VarFile string `json:"var_file"`
		Only    string `json:"only"`
		Files   []File `json:"files"`
		ID      string `json:"id"`
		source  string
	}
)

func fileHash(ctx context.Context, path string) (string, error) {
	f, info, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	buf := make([]byte, 128*1024)

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		n, e := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}

		if e == io.EOF {
			break
		}

		if e != nil {
			return "", e
		}
	}

	if err := unchanged(f, info, path); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func validRelative(p string) bool {
	return p != "" && !filepath.IsAbs(p) && filepath.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../")
}

// PlanInputs captures all packer and extension files plus the locked source
// image and prepare script. It does not invoke tools or access credentials.
func PlanInputs(ctx context.Context, root string, o Options) (Plan, error) {
	var p Plan
	if err := validatePlanOptions(root, o); err != nil {
		return p, err
	}

	if err := validatePlanInputDigests(o); err != nil {
		return p, err
	}

	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return p, err
	}

	p = Plan{Version: 1, Image: o.BakeImage, ImageID: o.ImageID, VarFile: o.VarFile, Only: o.Only, source: resolvedRoot}

	approved := approvedBakeInputs(o)
	if err := validateApprovedBakeInputs(approved); err != nil {
		return Plan{}, err
	}

	if err := checkComponents(resolvedRoot, filepath.Join(packerName, o.VarFile)); err != nil {
		return Plan{}, err
	}

	vars, err := readSmall(filepath.Join(resolvedRoot, packerName, o.VarFile), 1<<20)
	if err != nil {
		return Plan{}, err
	}

	if err := validateVars(vars, o.SourceSHA256); err != nil {
		return Plan{}, err
	}

	files, err := capturePlanFiles(ctx, resolvedRoot, o, approved)
	if err != nil {
		return Plan{}, err
	}

	p.Files = files

	return withPlanID(p)
}

func capturePlanFiles(ctx context.Context, root string, o Options, approved map[string]string) ([]File, error) {
	names, err := collectBakeNames(root)
	if err != nil {
		return nil, err
	}

	return collectPlanInputs(ctx, root, o, approved, names)
}

func withPlanID(p Plan) (Plan, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return Plan{}, err
	}

	sum := sha256.Sum256(b)
	p.ID = hex.EncodeToString(sum[:])

	return p, nil
}

func validatePlanOptions(root string, o Options) error {
	if !filepath.IsAbs(root) || !validRelative(o.VarFile) || filepath.Base(o.VarFile) != o.VarFile ||
		o.Only != "cloud-hypervisor.base" ||
		o.BakeImage == "" ||
		strings.ContainsAny(o.BakeImage, " \t\r\n\x00") {
		return errors.New("invalid bake inputs")
	}

	return nil
}

func validatePlanInputDigests(o Options) error {
	if !strings.HasPrefix(o.ImageID, "sha256:") {
		return errors.New("missing approved bake image ID")
	}

	if !validApprovedSHA256(o.SourceSHA256) {
		return errors.New("missing or invalid approved source image SHA256")
	}

	if !validApprovedSHA256(strings.TrimPrefix(o.ImageID, "sha256:")) {
		return errors.New("invalid approved bake image ID")
	}

	return nil
}

func validApprovedSHA256(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == value
}

func approvedBakeInputs(o Options) map[string]string {
	return map[string]string{
		"build/fedora-cloud-base.qcow2": o.SourceSHA256,
		buildFedoraCloudBaseRawPath:     o.RawSHA256,
		"build/CLOUDHV.fd":              o.FirmwareSHA256,
		"build/cloudinit.img":           o.CIDATASHA256,
	}
}

func validateApprovedBakeInputs(approved map[string]string) error {
	for _, value := range approved {
		if !validApprovedSHA256(value) {
			return errors.New("missing or invalid independently approved input digest")
		}
	}

	return nil
}

func collectBakeNames(root string) ([]string, error) {
	names := []string{
		"versions.lock.yaml",
		"build/fedora-cloud-base.qcow2",
		buildFedoraCloudBaseRawPath,
		"build/CLOUDHV.fd",
		"build/cloudinit.img",
	}
	for _, dir := range []string{packerName, extensionsLabel} {
		if err := appendBakeWalkPaths(root, dir, &names); err != nil {
			return nil, err
		}
	}

	return names, nil
}

func appendBakeWalkPaths(root, dir string, names *[]string) error {
	return filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}

		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("symlinked bake input")
		}

		if d.IsDir() {
			return nil
		}

		if !d.Type().IsRegular() {
			return errors.New("unsupported bake input")
		}

		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}

		*names = append(*names, rel)

		return nil
	})
}

func collectPlanInputs(
	ctx context.Context,
	root string,
	o Options,
	approved map[string]string,
	names []string,
) ([]File, error) {
	sort.Strings(names)

	seen := map[string]bool{}
	foundVars := false

	var files []File

	varsPath := filepath.Join(packerName, o.VarFile)

	for _, name := range names {
		if !validRelative(name) || seen[name] {
			return nil, errors.New("duplicate or invalid bake input")
		}

		seen[name] = true

		file, err := prepareBakeInput(ctx, root, name, approved)
		if err != nil {
			return nil, err
		}

		files = append(files, file)

		if name == varsPath {
			foundVars = true
		}
	}

	if !foundVars {
		return nil, fmt.Errorf("variables file not found: %s", o.VarFile)
	}

	return files, nil
}

func prepareBakeInput(
	ctx context.Context,
	root, name string,
	approved map[string]string,
) (File, error) {
	if err := checkComponents(root, name); err != nil {
		return File{}, err
	}

	info, err := os.Lstat(filepath.Join(root, name))
	if err := validateBakeInput(approved, name, info, err); err != nil {
		return File{}, err
	}

	h, err := fileHash(ctx, filepath.Join(root, name))
	if err != nil {
		return File{}, err
	}

	if expected, ok := approved[name]; ok && h != expected {
		return File{}, fmt.Errorf("approved input digest mismatch: %s", name)
	}

	return File{Path: filepath.ToSlash(name), SHA256: h}, nil
}

func validateBakeInput(approved map[string]string, name string, info os.FileInfo, e error) error {
	if e != nil {
		return e
	}

	if !info.Mode().IsRegular() {
		return errors.New("invalid bake input type")
	}

	if _, ok := approved[name]; ok && info.Size() == 0 {
		return fmt.Errorf("empty approved input: %s", name)
	}

	if name == buildFedoraCloudBaseRawPath && (info.Size() > 64<<30 || info.Size()%512 != 0) {
		return errors.New("raw input must be sector-aligned and at most 64 GiB")
	}

	return nil
}

var varLine = regexp.MustCompile(`^\s*([a-z_]+)\s*=\s*"([^"\\]*)"\s*(?:#.*)?$`)

// Only the paths consumed by this adapter and the independently supplied
// source checksum are accepted. Unknown HCL syntax for these keys fails closed.
func validateVars(data []byte, source string) error {
	want := map[string]string{
		"cloud_image_checksum": source,
		"cloud_image_path":     "../build/fedora-cloud-base.raw",
		"firmware_path":        "../build/CLOUDHV.fd",
		"cloudinit_disk_path":  "../build/cloudinit.img",
	}
	seen := map[string]bool{}

	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		key, _, _ := strings.Cut(trimmed, "=")

		key = strings.TrimSpace(key)
		if expected, ok := want[key]; ok {
			m := varLine.FindStringSubmatch(line)
			if len(m) != 3 || seen[key] || m[2] != expected {
				return fmt.Errorf("invalid Packer variable %s", key)
			}

			seen[key] = true
		}
	}

	if len(seen) != len(want) {
		return errors.New("missing required Packer variables")
	}

	return nil
}

func checkComponents(root, rel string) error {
	p := root
	for part := range strings.SplitSeq(filepath.FromSlash(rel), string(os.PathSeparator)) {
		p = filepath.Join(p, part)

		info, err := os.Lstat(p)
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("symlinked bake input")
		}
	}

	return nil
}

func (p Plan) validate() error {
	if p.Version != 1 || p.ID == "" || !filepath.IsAbs(p.source) {
		return errors.New("invalid bake plan")
	}

	saved := p.ID
	p.ID = ""

	b, err := json.Marshal(p)
	if err != nil {
		return err
	}

	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != saved {
		return errors.New("bake plan changed")
	}

	return nil
}
