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
	if !filepath.IsAbs(root) || !validRelative(o.VarFile) || filepath.Base(o.VarFile) != o.VarFile ||
		o.Only != "cloud-hypervisor.base" ||
		o.BakeImage == "" ||
		strings.ContainsAny(o.BakeImage, " \t\r\n\x00") {
		return p, errors.New("invalid bake inputs")
	}
	if !strings.HasPrefix(o.ImageID, "sha256:") {
		return p, errors.New("missing approved bake image ID")
	}
	sourceDigest, err := hex.DecodeString(o.SourceSHA256)
	if err != nil || len(sourceDigest) != 32 || hex.EncodeToString(sourceDigest) != o.SourceSHA256 {
		return p, errors.New("missing or invalid approved source image SHA256")
	}
	digest, err := hex.DecodeString(strings.TrimPrefix(o.ImageID, "sha256:"))
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != strings.TrimPrefix(o.ImageID, "sha256:") {
		return p, errors.New("invalid approved bake image ID")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return p, err
	}
	p = Plan{Version: 1, Image: o.BakeImage, ImageID: o.ImageID, VarFile: o.VarFile, Only: o.Only, source: root}
	approved := map[string]string{
		"build/fedora-cloud-base.qcow2": o.SourceSHA256,
		buildFedoraCloudBaseRawPath:     o.RawSHA256,
		"build/CLOUDHV.fd":              o.FirmwareSHA256,
		"build/cloudinit.img":           o.CIDATASHA256,
	}
	for _, value := range approved {
		raw, e := hex.DecodeString(value)
		if e != nil || len(raw) != 32 || hex.EncodeToString(raw) != value {
			return Plan{}, errors.New("missing or invalid independently approved input digest")
		}
	}
	if err := checkComponents(root, filepath.Join(packerName, o.VarFile)); err != nil {
		return Plan{}, err
	}
	vars, err := readSmall(filepath.Join(root, packerName, o.VarFile), 1<<20)
	if err != nil {
		return Plan{}, err
	}
	if err := validateVars(vars, o.SourceSHA256); err != nil {
		return Plan{}, err
	}
	names := []string{
		"versions.lock.yaml",
		"build/fedora-cloud-base.qcow2",
		buildFedoraCloudBaseRawPath,
		"build/CLOUDHV.fd",
		"build/cloudinit.img",
	}
	for _, dir := range []string{packerName, extensionsLabel} {
		err = filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, e error) error {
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
			names = append(names, rel)
			return nil
		})
		if err != nil {
			return Plan{}, err
		}
	}
	sort.Strings(names)
	seen := map[string]bool{}
	foundVars := false
	for _, name := range names {
		if !validRelative(name) || seen[name] {
			return Plan{}, errors.New("duplicate or invalid bake input")
		}
		seen[name] = true
		if e := checkComponents(root, name); e != nil {
			return Plan{}, e
		}
		info, e := os.Lstat(filepath.Join(root, name))
		if err := validateBakeInput(approved, name, info, e); err != nil {
			return Plan{}, err
		}
		h, e := fileHash(ctx, filepath.Join(root, name))
		if e != nil {
			return Plan{}, e
		}
		if expected, ok := approved[name]; ok && h != expected {
			return Plan{}, fmt.Errorf("approved input digest mismatch: %s", name)
		}
		p.Files = append(p.Files, File{Path: filepath.ToSlash(name), SHA256: h})
		if name == filepath.Join(packerName, o.VarFile) {
			foundVars = true
		}
	}
	if !foundVars {
		return Plan{}, fmt.Errorf("variables file not found: %s", o.VarFile)
	}
	b, err := json.Marshal(p)
	if err != nil {
		return Plan{}, err
	}
	sum := sha256.Sum256(b)
	p.ID = hex.EncodeToString(sum[:])
	return p, nil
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
	for _, line := range strings.Split(string(data), "\n") {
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
