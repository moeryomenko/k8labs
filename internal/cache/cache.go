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
	for index, a := range artifacts {
		if err := validateInventoryArtifact(index, seen, a); err != nil {
			return err
		}

		seen[a.CachePath] = true
	}

	return nil
}

func validateInventoryImages(seen map[string]bool, images []Image) ([]Image, error) {
	normalized := make([]Image, 0, len(images))

	for index, im := range images {
		out, err := validateInventoryImage(index, seen, im)
		if err != nil {
			return nil, err
		}

		seen[im.CachePath] = true

		normalized = append(normalized, out)
	}

	return normalized, nil
}

func validateInventoryArtifact(index int, seen map[string]bool, a Artifact) error {
	location := fmt.Sprintf("lock.artifacts[%d]", index)

	if strings.TrimSpace(a.ID) == "" {
		return fmt.Errorf("%s.id must be a non-empty string", location)
	}

	if err := validateInventoryCachePath(location+".cache_path", seen, a.CachePath); err != nil {
		return err
	}

	if !isSHA256(a.SHA256) {
		return fmt.Errorf("%s.sha256 must be a hexadecimal SHA-256 digest", location)
	}

	if !validArtifactURL(a.URL) {
		return fmt.Errorf("%s.url must use HTTPS", location)
	}

	return nil
}

func validateInventoryCachePath(location string, seen map[string]bool, path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%s must be a non-empty relative path", location)
	}

	if filepath.IsAbs(path) || hasParentPath(path) {
		return fmt.Errorf("%s must stay inside the cache", location)
	}

	if !safePath(path) {
		return fmt.Errorf("%s must stay inside the cache", location)
	}

	if seen[path] {
		return fmt.Errorf("%s duplicates another cache path", location)
	}

	return nil
}

func hasParentPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return true
		}
	}

	return false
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

func validateInventoryImage(index int, seen map[string]bool, im Image) (Image, error) {
	location := fmt.Sprintf("lock.oci_images[%d]", index)

	if strings.TrimSpace(im.ID) == "" {
		return Image{}, fmt.Errorf("%s.id must be a non-empty string", location)
	}

	if err := validateInventoryCachePath(location+".cache_path", seen, im.CachePath); err != nil {
		return Image{}, err
	}

	reference, digest, err := normalizeImageReference(im.Reference)
	if err != nil {
		return Image{}, fmt.Errorf("%s.reference must be pinned by a sha256 digest", location)
	}

	if !isSHA256(digest) {
		return Image{}, fmt.Errorf("%s.reference must end with a full sha256 digest", location)
	}

	if !validPlatform(im.Platform) {
		return Image{}, fmt.Errorf("%s.platform must be OS/architecture", location)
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
	if strings.TrimSpace(p) == "" || p == "." || filepath.IsAbs(p) || filepath.Clean(p) != p || p == ".." ||
		strings.HasPrefix(p, "../") {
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
	problem, bad, err := verifyArtifactChecked(r, a, r.Name())
	if err != nil {
		return err.Error(), true
	}

	return problem, bad
}

func verifyArtifactChecked(
	r *os.Root,
	a Artifact,
	directory string,
) (problem string, bad bool, resultErr error) {
	missing := fmt.Sprintf("missing artifact: %s (%s)", a.ID, a.CachePath)
	if err := requireRegular(r, a.CachePath); err != nil {
		return missing, true, nil
	}

	fullPath := filepath.Join(directory, filepath.FromSlash(a.CachePath))

	f, err := r.OpenFile(a.CachePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, cacheReadError(fullPath, err)
	}

	stat, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return "", false, cacheReadError(fullPath, statErr)
	}

	if !stat.Mode().IsRegular() {
		_ = f.Close()
		return missing, true, nil
	}

	h := sha256.New()
	_, copyErr := io.Copy(h, f)

	closeErr := f.Close()

	if copyErr != nil {
		return "", false, cacheReadError(fullPath, copyErr)
	}

	if closeErr != nil || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fmt.Sprintf("checksum mismatch: %s (%s)", a.ID, a.CachePath), true, nil
	}

	return "", false, nil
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
