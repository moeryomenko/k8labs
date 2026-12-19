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

// OS returns the operating-system component of the image platform.
func (im Image) OS() string {
	osName, _, ok := strings.Cut(im.Platform, "/")
	if !ok {
		return ""
	}

	return osName
}

// Architecture returns the architecture component of the image platform.
func (im Image) Architecture() string {
	_, arch, ok := strings.Cut(im.Platform, "/")
	if !ok {
		return ""
	}

	return arch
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
	if err := validateInventoryArtifacts(seen, v.Artifacts); err != nil {
		return Inventory{}, err
	}

	images, err := validateInventoryImages(seen, v.Images)
	if err != nil {
		return Inventory{}, err
	}

	return Inventory{digest, v.Artifacts, images}, nil
}

func validateInventoryArtifacts(seen map[string]bool, artifacts []Artifact) error {
	for _, a := range artifacts {
		if err := validateInventoryArtifact(seen, a); err != nil {
			return err
		}

		seen[a.CachePath] = true
	}

	return nil
}

func validateInventoryImages(seen map[string]bool, images []Image) ([]Image, error) {
	normalized := make([]Image, 0, len(images))

	for _, im := range images {
		out, err := validateInventoryImage(seen, im)
		if err != nil {
			return nil, err
		}

		seen[im.CachePath] = true

		normalized = append(normalized, out)
	}

	return normalized, nil
}

func validateInventoryArtifact(seen map[string]bool, a Artifact) error {
	if strings.TrimSpace(a.ID) == "" || !safePath(a.CachePath) || seen[a.CachePath] || len(a.SHA256) != 64 {
		return fmt.Errorf("invalid artifact %q", a.ID)
	}

	if !isSHA256(a.SHA256) {
		return fmt.Errorf("invalid artifact digest %q", a.ID)
	}

	if !validArtifactURL(a.URL) {
		return fmt.Errorf("invalid artifact URL %q", a.ID)
	}

	return nil
}

func isSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}

	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}

	return true
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validArtifactURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func validateInventoryImage(seen map[string]bool, im Image) (Image, error) {
	if strings.TrimSpace(im.ID) == "" || !safePath(im.CachePath) || seen[im.CachePath] {
		return Image{}, fmt.Errorf("invalid image %q", im.ID)
	}

	reference, digest, err := normalizeImageReference(im.Reference)
	if err != nil {
		return Image{}, fmt.Errorf("invalid image %q", im.ID)
	}

	if !isSHA256(digest) {
		return Image{}, fmt.Errorf("invalid image digest %q", im.ID)
	}

	if !validPlatform(im.Platform) {
		return Image{}, fmt.Errorf("invalid image %q", im.ID)
	}

	im.Reference = reference

	return im, nil
}

func normalizeImageReference(reference string) (normalized, digest string, resultErr error) {
	const marker = "@sha256:"

	index := strings.LastIndex(reference, marker)
	if index <= 0 || strings.Index(reference, marker) != index {
		return "", "", fmt.Errorf("invalid image reference")
	}

	repository := stripImageTag(reference[:index])

	digest = reference[index+len(marker):]
	if repository == "" || digest == "" {
		return "", "", fmt.Errorf("invalid image reference")
	}

	return repository + marker + digest, digest, nil
}

func stripImageTag(repository string) string {
	slash := strings.LastIndex(repository, "/")
	last := repository
	prefix := ""

	if slash >= 0 {
		prefix = repository[:slash+1]
		last = repository[slash+1:]
	}

	if colon := strings.LastIndex(last, ":"); colon >= 0 {
		return prefix + last[:colon]
	}

	return repository
}

func validPlatform(platform string) bool {
	osName, arch, ok := strings.Cut(platform, "/")
	return ok && osName != "" && arch != "" && !strings.Contains(arch, "/")
}

func safePath(p string) bool {
	if strings.TrimSpace(p) == "" || p == "." || filepath.IsAbs(p) || filepath.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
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
