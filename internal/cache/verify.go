package cache

import (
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
	"reflect"
	"strings"
	"syscall"
)

type imageEntry struct {
	ID             string `json:"id"`
	CachePath      string `json:"cache_path"`
	Reference      string `json:"reference"`
	ManifestDigest string `json:"manifest_digest"`
	Platform       string `json:"platform"`
}
type artifactEntry struct {
	ID        string `json:"id"`
	CachePath string `json:"cache_path"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
}

const (
	metadataLimit     = 64 << 20
	lockMetadata      = "lock.json"
	artifactsMetadata = "artifacts.json"
	ociMetadata       = "oci-images.json"
	checksumsMetadata = "checksums.txt"
	completeMetadata  = "complete.json"
)

func readFile(r *os.Root, p string) ([]byte, error) {
	if err := requireRegular(r, p); err != nil {
		return nil, err
	}

	f, err := r.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not regular", p)
	}

	if info.Size() > metadataLimit {
		return nil, fmt.Errorf("%s exceeds metadata size limit", p)
	}

	data, err := io.ReadAll(io.LimitReader(f, metadataLimit+1))
	if err != nil {
		return nil, err
	}

	if len(data) > metadataLimit {
		return nil, fmt.Errorf("%s exceeds metadata size limit", p)
	}

	return data, nil
}

func readJSON(r *os.Root, p string, v any) error {
	b, e := readFile(r, p)
	if e != nil {
		return e
	}

	return json.Unmarshal(b, v)
}

// Verify checks generation metadata, artifact hashes and OCI blob identities.
// Problem order and wording match the historical implementation so the CLI and
// offline cache commands report the same faults.
func (i Inventory) Verify(root string) []string {
	digestPath := filepath.Join("locks", i.Digest)
	directory := filepath.Join(root, "locks", i.Digest)

	outer, err := os.OpenRoot(root)
	if err != nil {
		if os.IsNotExist(err) {
			return directoryProblems(fs.ErrNotExist, directory)
		}

		return []string{err.Error()}
	}

	defer func() { _ = outer.Close() }()

	if err = rejectLinks(outer, digestPath); err != nil {
		return directoryProblems(err, directory)
	}

	r, err := outer.OpenRoot(digestPath)
	if err != nil {
		return directoryProblems(err, directory)
	}

	defer func() { _ = r.Close() }()

	return i.verifyGeneration(r)
}

func directoryProblems(err error, directory string) []string {
	if errors.Is(err, fs.ErrNotExist) {
		return []string{fmt.Sprintf("cache directory is missing: %s", directory)}
	}

	return []string{err.Error()}
}

func (i Inventory) verifyGeneration(r *os.Root) []string {
	if problems := missingMetadataProblems(r); len(problems) > 0 {
		return problems
	}

	var problems []string

	problems = verifyLockMetadata(r, i.Digest, problems)
	problems = verifyInventoryJSON(
		r,
		artifactsMetadata,
		"artifacts.json does not match the active lock inventory",
		artifactEntries(i.Artifacts),
		problems,
	)
	problems = verifyInventoryJSON(
		r,
		ociMetadata,
		"oci-images.json does not match the active lock inventory",
		imageEntries(i.Images),
		problems,
	)
	problems = verifyChecksums(r, i.Artifacts, problems)

	problems = verifyArtifactFiles(r, i.Artifacts, problems)
	for _, image := range i.Images {
		problems = validateImageLayout(r, image, problems)
	}

	return verifyCompletionMarker(r, i, problems)
}

func missingMetadataProblems(r *os.Root) []string {
	required := [...]string{
		lockMetadata,
		checksumsMetadata,
		artifactsMetadata,
		ociMetadata,
		completeMetadata,
	}

	var problems []string

	for _, name := range required {
		info, err := r.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			problems = append(problems, "missing cache metadata: "+name)
		}
	}

	return problems
}

func verifyLockMetadata(r *os.Root, digest string, problems []string) []string {
	data, err := readFile(r, lockMetadata)
	if err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %v", lockMetadata, err))
	}

	var document any
	if err = json.Unmarshal(data, &document); err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %v", lockMetadata, err))
	}

	object, ok := document.(map[string]any)
	if !ok {
		return append(problems, "lock.json does not match the active lock")
	}

	if _, ok = object["schema_version"]; !ok {
		return append(problems, "lock.json does not match the active lock")
	}

	if sha256Hex(data) != digest {
		return append(problems, "lock.json does not match the active lock: lock digest mismatch")
	}

	return problems
}

func verifyInventoryJSON(
	r *os.Root,
	name, mismatch string,
	expected any,
	problems []string,
) []string {
	var actual any
	if err := readJSON(r, name, &actual); err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %v", name, err))
	}

	if !inventoryJSONMatches(actual, expected) {
		return append(problems, mismatch)
	}

	return problems
}

func verifyChecksums(r *os.Root, artifacts []Artifact, problems []string) []string {
	data, err := readFile(r, checksumsMetadata)
	if err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %v", checksumsMetadata, err))
	}

	expected := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		expected = append(expected, fmt.Sprintf("%s  %s", a.SHA256, a.CachePath))
	}

	if !equalChecksumLines(string(data), expected) {
		return append(problems, "checksums.txt does not match the active lock inventory")
	}

	return problems
}

func equalChecksumLines(actual string, expected []string) bool {
	actual = strings.ReplaceAll(actual, "\r\n", "\n")
	if actual == "" {
		return len(expected) == 0
	}

	actual = strings.TrimSuffix(actual, "\n")

	return reflect.DeepEqual(strings.Split(actual, "\n"), expected)
}

func verifyArtifactFiles(r *os.Root, artifacts []Artifact, problems []string) []string {
	for _, artifact := range artifacts {
		if problem, bad := verifyArtifact(r, artifact); bad {
			problems = append(problems, problem)
		}
	}

	return problems
}

func artifactEntries(artifacts []Artifact) []artifactEntry {
	entries := make([]artifactEntry, 0, len(artifacts))
	for _, artifact := range artifacts {
		entries = append(entries, artifactEntry(artifact))
	}

	return entries
}

func imageEntries(images []Image) []imageEntry {
	entries := make([]imageEntry, 0, len(images))
	for _, image := range images {
		ref, digest, _ := strings.Cut(image.Reference, "@")

		slash := strings.LastIndex(ref, "/")
		if tag := strings.LastIndex(ref, ":"); tag > slash {
			ref = ref[:tag]
		}

		entries = append(entries, imageEntry{
			ID:             image.ID,
			CachePath:      image.CachePath,
			Reference:      ref + "@" + digest,
			ManifestDigest: digest,
			Platform:       image.Platform,
		})
	}

	return entries
}

func inventoryJSONMatches(actual, expected any) bool {
	b, err := json.Marshal(expected)
	if err != nil {
		return false
	}

	var want any
	if err := json.Unmarshal(b, &want); err != nil {
		return false
	}

	return reflect.DeepEqual(actual, want)
}

func validateImageLayout(r *os.Root, im Image, problems []string) []string {
	base := path.Join(filepath.ToSlash(im.CachePath))
	problems = validateLayoutMarker(r, base, im.ID, problems)

	var index any
	if err := readJSON(r, path.Join(base, "index.json"), &index); err != nil {
		return append(problems, fmt.Sprintf(
			"invalid OCI index for %s: %s",
			im.ID,
			legacyReadError(err),
		))
	}

	descriptor, problems, ok := singleManifestDigest(index, im.ID, problems)
	if !ok {
		return problems
	}

	want := digestFromReference(im.Reference)
	if descriptor != want {
		problems = append(problems, fmt.Sprintf(
			"OCI manifest digest mismatch for %s: got %q, want %s",
			im.ID,
			descriptor,
			want,
		))
	}

	manifestPath, problems, ok := validateOCIBlob(
		r,
		base,
		descriptor,
		"manifest "+im.ID,
		problems,
	)
	if !ok {
		return problems
	}

	var manifest any
	if err := readJSON(r, manifestPath, &manifest); err != nil {
		return append(problems, fmt.Sprintf("invalid OCI manifest for %s: %v", im.ID, err))
	}

	object, ok := manifest.(map[string]any)
	if !ok {
		return append(problems, fmt.Sprintf("invalid OCI manifest for %s", im.ID))
	}

	return validateManifestDetails(r, base, im, object, problems)
}

func validateLayoutMarker(r *os.Root, base, id string, problems []string) []string {
	var marker any
	if err := readJSON(r, path.Join(base, "oci-layout"), &marker); err != nil {
		return append(problems, fmt.Sprintf(
			"invalid OCI layout marker for %s: %s",
			id,
			legacyReadError(err),
		))
	}

	object, ok := marker.(map[string]any)
	if !ok || len(object) != 1 || object["imageLayoutVersion"] != "1.0.0" {
		return append(problems, fmt.Sprintf("invalid OCI layout marker for %s", id))
	}

	return problems
}

func singleManifestDigest(index any, id string, problems []string) (digest string, updated []string, ok bool) {
	object, isObject := index.(map[string]any)
	if !isObject {
		return "", append(problems, fmt.Sprintf("OCI index for %s must contain exactly one manifest", id)), false
	}

	descriptors, isList := object["manifests"].([]any)
	if !isList || len(descriptors) != 1 {
		return "", append(problems, fmt.Sprintf("OCI index for %s must contain exactly one manifest", id)), false
	}

	descriptor, isObject := descriptors[0].(map[string]any)
	if !isObject {
		return "", append(problems, fmt.Sprintf("OCI index for %s must contain exactly one manifest", id)), false
	}

	value, _ := descriptor["digest"].(string)

	return value, problems, true
}

func validateManifestDetails(
	r *os.Root,
	base string,
	im Image,
	manifest map[string]any,
	problems []string,
) []string {
	rawConfig, exists := manifest["config"]

	config, ok := rawConfig.(map[string]any)
	if !exists || !ok {
		return append(problems, fmt.Sprintf("OCI manifest for %s has no config descriptor", im.ID))
	}

	configDigest, _ := config["digest"].(string)
	configPath, problems, configOK := validateOCIBlob(
		r,
		base,
		configDigest,
		"config "+im.ID,
		problems,
	)

	problems = validateLayers(r, base, im.ID, manifest["layers"], problems)
	if !configOK {
		return problems
	}

	var configData any
	if err := readJSON(r, configPath, &configData); err != nil {
		return append(problems, fmt.Sprintf("invalid OCI config for %s: %v", im.ID, err))
	}

	return validatePlatform(im, configData, problems)
}

func validateLayers(r *os.Root, base, id string, raw any, problems []string) []string {
	layers, ok := raw.([]any)
	if !ok {
		return problems
	}

	for index, layer := range layers {
		object, isObject := layer.(map[string]any)

		digest, hasDigest := "", false
		if isObject {
			digest, hasDigest = object["digest"].(string)
		}

		if !hasDigest {
			problems = append(problems, fmt.Sprintf("invalid OCI layer descriptor %d for %s", index, id))
			continue
		}

		_, problems, _ = validateOCIBlob(
			r,
			base,
			digest,
			fmt.Sprintf("layer %d for %s", index, id),
			problems,
		)
	}

	return problems
}

func validatePlatform(im Image, config any, problems []string) []string {
	object, _ := config.(map[string]any)
	osName, _ := object["os"].(string)

	arch, _ := object["architecture"].(string)
	if osName+"/"+arch != im.Platform {
		problems = append(problems, fmt.Sprintf(
			"OCI platform mismatch for %s: got %s/%s, want %s",
			im.ID,
			osName,
			arch,
			im.Platform,
		))
	}

	return problems
}

func validateOCIBlob(
	r *os.Root,
	base, digest, description string,
	problems []string,
) (blobPath string, updated []string, ok bool) {
	hexDigest, parsed := strings.CutPrefix(digest, "sha256:")
	if !parsed || len(hexDigest) != 64 || strings.ToLower(hexDigest) != hexDigest {
		problems = append(problems, fmt.Sprintf("invalid OCI digest for %s: %q", description, digest))
		return "", problems, false
	}

	if _, err := hex.DecodeString(hexDigest); err != nil {
		problems = append(problems, fmt.Sprintf("invalid OCI digest for %s: %q", description, digest))
		return "", problems, false
	}

	blobPath = path.Join(base, "blobs/sha256", hexDigest)
	if err := requireRegular(r, blobPath); err != nil {
		problems = append(problems, fmt.Sprintf("missing OCI blob for %s: %s", description, digest))
		return "", problems, false
	}

	f, err := r.OpenFile(blobPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		problems = append(problems, fmt.Sprintf("missing OCI blob for %s: %s", description, digest))
		return "", problems, false
	}

	h := sha256.New()
	_, copyErr := io.Copy(h, f)

	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || hex.EncodeToString(h.Sum(nil)) != hexDigest {
		problems = append(problems, fmt.Sprintf(
			"checksum mismatch for OCI blob %s: %s",
			description,
			digest,
		))

		return "", problems, false
	}

	return blobPath, problems, true
}

func digestFromReference(reference string) string {
	_, digest, ok := strings.Cut(reference, "@")
	if !ok {
		return ""
	}

	return digest
}

func legacyReadError(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "No such file or directory (os error 2)"
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied (os error 13)"
	default:
		return err.Error()
	}
}

func verifyImage(r *os.Root, im Image) error {
	problems := validateImageLayout(r, im, nil)
	if len(problems) == 0 {
		return nil
	}

	return errors.New(strings.Join(problems, "; "))
}

func verifyCompletionMarker(r *os.Root, i Inventory, problems []string) []string {
	var marker struct {
		SchemaVersion int    `json:"schema_version"`
		LockSHA       string `json:"lock_sha256"`
		ArtifactCount int    `json:"artifact_count"`
		ImageCount    int    `json:"oci_image_count"`
	}
	if err := readJSON(r, completeMetadata, &marker); err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %v", completeMetadata, err))
	}

	if marker.SchemaVersion != 1 ||
		marker.LockSHA != i.Digest ||
		marker.ArtifactCount != len(i.Artifacts) ||
		marker.ImageCount != len(i.Images) {
		problems = append(problems, "complete.json does not describe the active lock")
	}

	return problems
}
