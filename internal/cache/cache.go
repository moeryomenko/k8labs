// Package cache inspects lock-addressed cache generations without mutation.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type Artifact struct {
	ID        string `yaml:"id"`
	CachePath string `yaml:"cache_path"`
	SHA256    string `yaml:"sha256"`
	URL       string `yaml:"url"`
}
type Image struct {
	ID        string `yaml:"id"`
	CachePath string `yaml:"cache_path"`
	Reference string `yaml:"reference"`
	Platform  string `yaml:"platform"`
}
type Inventory struct {
	Digest    string
	Artifacts []Artifact
	Images    []Image
}

func ReadInventory(data []byte) (Inventory, error) {
	var v struct {
		SchemaVersion int        `yaml:"schema_version"`
		Artifacts     []Artifact `yaml:"artifacts"`
		Images        []Image    `yaml:"oci_images"`
	}
	if err := yaml.Unmarshal(data, &v); err != nil {
		return Inventory{}, err
	}

	if v.SchemaVersion != 2 {
		return Inventory{}, fmt.Errorf("unsupported lock schema %d", v.SchemaVersion)
	}

	if len(v.Artifacts) == 0 && len(v.Images) == 0 {
		return Inventory{}, fmt.Errorf("empty lock inventory")
	}

	digest, err := lockfile.Digest(data)
	if err != nil {
		return Inventory{}, err
	}

	seen := map[string]bool{}
	for _, a := range v.Artifacts {
		if err := validateInventoryArtifact(seen, a); err != nil {
			return Inventory{}, err
		}

		seen[a.CachePath] = true
	}

	if err := validateInventoryImages(seen, v.Images); err != nil {
		return Inventory{}, err
	}

	return Inventory{digest, v.Artifacts, v.Images}, nil
}

func validateInventoryImages(seen map[string]bool, images []Image) error {
	for _, im := range images {
		dig, digErr := validateInventoryImage(seen, im)
		if digErr != nil {
			return digErr
		}

		if _, err := hex.DecodeString(dig); err != nil {
			return fmt.Errorf("invalid image digest %q", im.ID)
		}

		seen[im.CachePath] = true
	}

	return nil
}

func validateInventoryArtifact(seen map[string]bool, a Artifact) error {
	if a.ID == "" || !safePath(a.CachePath) || seen[a.CachePath] || len(a.SHA256) != 64 {
		return fmt.Errorf("invalid artifact %q", a.ID)
	}

	if _, err := hex.DecodeString(a.SHA256); err != nil || strings.ToLower(a.SHA256) != a.SHA256 {
		return fmt.Errorf("invalid artifact digest %q", a.ID)
	}

	if !validArtifactURL(a.URL) {
		return fmt.Errorf("invalid artifact URL %q", a.ID)
	}

	return nil
}

func validArtifactURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func validateInventoryImage(seen map[string]bool, im Image) (string, error) {
	if im.ID == "" || !safePath(im.CachePath) || seen[im.CachePath] || !strings.Contains(im.Reference, "@sha256:") ||
		strings.Count(im.Platform, "/") != 1 ||
		strings.HasPrefix(im.Platform, "/") ||
		strings.HasSuffix(im.Platform, "/") {
		return "", fmt.Errorf("invalid image %q", im.ID)
	}

	_, dig, _ := strings.Cut(im.Reference, "@sha256:")
	if len(dig) != 64 || strings.ToLower(dig) != dig {
		return "", fmt.Errorf("invalid image digest %q", im.ID)
	}

	return dig, nil
}

func safePath(p string) bool {
	if p == "" || p == "." || filepath.IsAbs(p) || filepath.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return false
	}

	switch p {
	case "lock.json", "artifacts.json", "oci-images.json", "checksums.txt", "complete.json":
		return false
	}

	return true
}
func (i Inventory) Directory(root string) string { return filepath.Join(root, "locks", i.Digest) }

// VerifyArtifacts checks all locked files and returns every detected problem.
// OCI layouts and generation metadata need separate verification before this
// inventory can be considered a complete cache.
func (i Inventory) VerifyArtifacts(root string) (problems []string) {
	outer, err := os.OpenRoot(root)
	if err != nil {
		return []string{err.Error()}
	}
	defer func() {
		if e := outer.Close(); e != nil {
			problems = append(problems, e.Error())
		}
	}()

	if err := rejectLinks(outer, filepath.Join("locks", i.Digest)); err != nil {
		return []string{err.Error()}
	}

	r, err := outer.OpenRoot(filepath.Join("locks", i.Digest))
	if err != nil {
		return []string{err.Error()}
	}

	defer func() {
		if e := r.Close(); e != nil {
			problems = append(problems, e.Error())
		}
	}()

	for _, a := range i.Artifacts {
		if problem, bad := verifyArtifact(r, a); bad {
			problems = append(problems, problem)
		}
	}

	return problems
}

func verifyArtifact(r *os.Root, a Artifact) (string, bool) {
	if err := requireRegular(r, a.CachePath); err != nil {
		return fmt.Sprintf("missing artifact: %s (%s)", a.ID, a.CachePath), true
	}

	f, err := r.OpenFile(a.CachePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Sprintf("missing artifact: %s (%s)", a.ID, a.CachePath), true
	}

	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Sprintf("missing artifact: %s (%s)", a.ID, a.CachePath), true
	}

	h := sha256.New()
	_, err = io.Copy(h, f)

	closeErr := f.Close()
	if err != nil || closeErr != nil || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fmt.Sprintf("checksum mismatch: %s (%s)", a.ID, a.CachePath), true
	}

	return "", false
}

// isolatedRoot rejects aliases so a chosen isolated path cannot silently point
// into a different store. The immediate parent must already exist.
func isolatedRoot(root string, mayNotExist bool) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == string(filepath.Separator) {
		return fmt.Errorf("invalid isolated root")
	}

	parent := filepath.Dir(root)

	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}

	if resolved != parent {
		return fmt.Errorf("isolated root parent contains a symlink")
	}

	resolved, err = filepath.EvalSymlinks(root)
	if os.IsNotExist(err) && mayNotExist {
		return nil
	}

	if err != nil {
		return err
	}

	if resolved != root {
		return fmt.Errorf("isolated root is a symlink")
	}

	return nil
}
