package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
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
	problems, err := i.VerifyDetailed(root)
	if err != nil {
		return append(problems, err.Error())
	}

	return problems
}

func (i Inventory) VerifyDetailed(root string) ([]string, error) {
	digestPath := filepath.Join("locks", i.Digest)
	directory := filepath.Join(root, "locks", i.Digest)

	outer, err := os.OpenRoot(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{fmt.Sprintf("cache directory is missing: %s", directory)}, nil
		}

		return []string{err.Error()}, nil
	}

	defer func() { _ = outer.Close() }()

	if err = rejectLinks(outer, digestPath); err != nil {
		return directoryProblems(err, directory), nil
	}

	r, err := outer.OpenRoot(digestPath)
	if err != nil {
		return directoryProblems(err, directory), nil
	}

	defer func() { _ = r.Close() }()

	return i.verifyGeneration(r, directory)
}

func directoryProblems(err error, directory string) []string {
	if isMissingDirectory(err) {
		return []string{fmt.Sprintf("cache directory is missing: %s", directory)}
	}

	return []string{err.Error()}
}

func isMissingDirectory(err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return true
	}

	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error() == "not a directory"
	}

	return err != nil && err.Error() == "not a directory"
}

func (i Inventory) verifyGeneration(r *os.Root, directory string) ([]string, error) {
	if problems := missingMetadataProblems(r); len(problems) > 0 {
		return problems, nil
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

	var err error

	problems, err = verifyChecksums(r, directory, i.Artifacts, problems)
	if err != nil {
		return nil, err
	}

	problems, err = verifyArtifactFiles(r, directory, i.Artifacts, problems)
	if err != nil {
		return nil, err
	}

	for _, image := range i.Images {
		problems = validateImageLayout(r, image, problems)
	}

	return verifyCompletionMarker(r, i, problems), nil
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
		return append(problems, fmt.Sprintf("invalid %s: %s", lockMetadata, legacyReadError(err)))
	}

	var document any
	if err = json.Unmarshal(data, &document); err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %s", lockMetadata, legacyReadError(err)))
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
		return append(problems, fmt.Sprintf("invalid %s: %s", name, legacyReadError(err)))
	}

	if !inventoryJSONMatches(actual, expected) {
		return append(problems, mismatch)
	}

	return problems
}

func verifyChecksums(
	r *os.Root,
	directory string,
	artifacts []Artifact,
	problems []string,
) ([]string, error) {
	data, err := readFile(r, checksumsMetadata)
	if err != nil {
		if isOSError(err) {
			return nil, cacheReadError(filepath.Join(directory, checksumsMetadata), err)
		}

		return append(problems, fmt.Sprintf("invalid %s: %s", checksumsMetadata, legacyReadError(err))), nil
	}

	expected := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		expected = append(expected, fmt.Sprintf("%s  %s", a.SHA256, a.CachePath))
	}

	if !equalChecksumLines(string(data), expected) {
		return append(problems, "checksums.txt does not match the active lock inventory"), nil
	}

	return problems, nil
}

func isOSError(err error) bool {
	var errno syscall.Errno
	return errors.As(err, &errno)
}

func cacheReadError(filePath string, err error) error {
	return fmt.Errorf("failed to read %s\n  caused by: %s", filePath, legacyReadError(err))
}

func equalChecksumLines(actual string, expected []string) bool {
	actual = strings.ReplaceAll(actual, "\r\n", "\n")
	if actual == "" {
		return len(expected) == 0
	}

	actual = strings.TrimSuffix(actual, "\n")

	return reflect.DeepEqual(strings.Split(actual, "\n"), expected)
}

func verifyArtifactFiles(
	r *os.Root,
	directory string,
	artifacts []Artifact,
	problems []string,
) ([]string, error) {
	for _, artifact := range artifacts {
		problem, bad, err := verifyArtifactChecked(r, artifact, directory)
		if err != nil {
			return nil, err
		}

		if bad {
			problems = append(problems, problem)
		}
	}

	return problems, nil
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
		return append(problems, fmt.Sprintf("invalid OCI manifest for %s: %s", im.ID, legacyReadError(err)))
	}

	return validateManifestDetails(r, base, im, manifest, problems)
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
	manifest any,
	problems []string,
) []string {
	object, ok := manifest.(map[string]any)
	if !ok {
		return append(problems, fmt.Sprintf("OCI manifest for %s has no config descriptor", im.ID))
	}

	rawConfig, exists := object["config"]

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

	problems = validateLayers(r, base, im.ID, object["layers"], problems)
	if !configOK {
		return problems
	}

	var configData any
	if err := readJSON(r, configPath, &configData); err != nil {
		return append(problems, fmt.Sprintf("invalid OCI config for %s: %s", im.ID, legacyReadError(err)))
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
		problems = append(problems, fmt.Sprintf(
			"checksum mismatch for OCI blob %s: %s (failed to read %s)",
			description,
			digest,
			filepath.Join(r.Name(), filepath.FromSlash(blobPath)),
		))

		return "", problems, false
	}

	h := sha256.New()
	_, copyErr := io.Copy(h, f)

	closeErr := f.Close()

	if copyErr != nil {
		problems = append(problems, fmt.Sprintf(
			"checksum mismatch for OCI blob %s: %s (failed to read %s)",
			description,
			digest,
			filepath.Join(r.Name(), filepath.FromSlash(blobPath)),
		))

		return "", problems, false
	}

	if closeErr != nil || hex.EncodeToString(h.Sum(nil)) != hexDigest {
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
	var errno syscall.Errno
	if errors.As(err, &errno) {
		message := errno.Error()
		if message != "" {
			message = strings.ToUpper(message[:1]) + message[1:]
		}

		return fmt.Sprintf("%s (os error %d)", message, int(errno))
	}

	return err.Error()
}

func verifyImage(r *os.Root, im Image) error {
	problems := validateImageLayout(r, im, nil)
	if len(problems) == 0 {
		return nil
	}

	return errors.New(strings.Join(problems, "; "))
}

type completionMarker struct {
	LockSHA       string
	ArtifactCount uint64
	ImageCount    uint64
}

func verifyCompletionMarker(r *os.Root, i Inventory, problems []string) []string {
	marker, err := decodeCompletionMarker(r)
	if err != nil {
		return append(problems, fmt.Sprintf("invalid %s: %s", completeMetadata, legacyReadError(err)))
	}

	if marker.LockSHA != i.Digest ||
		marker.ArtifactCount != uint64(len(i.Artifacts)) ||
		marker.ImageCount != uint64(len(i.Images)) {
		problems = append(problems, "complete.json does not describe the active lock")
	}

	return problems
}

func decodeCompletionMarker(r *os.Root) (completionMarker, error) {
	data, err := readFile(r, completeMetadata)
	if err != nil {
		return completionMarker{}, err
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return completionMarker{}, err
	}

	if fields == nil {
		return completionMarker{}, fmt.Errorf("invalid type: null, expected struct CompletionMarker")
	}

	return parseCompletionFields(fields)
}

func parseCompletionFields(fields map[string]json.RawMessage) (completionMarker, error) {
	if _, err := completionUintField(fields, "schema_version", math.MaxUint32); err != nil {
		return completionMarker{}, err
	}

	lockSHA, err := completionStringField(fields, "lock_sha256")
	if err != nil {
		return completionMarker{}, err
	}

	artifactCount, err := completionUintField(fields, "artifact_count", math.MaxUint64)
	if err != nil {
		return completionMarker{}, err
	}

	imageCount, err := completionUintField(fields, "oci_image_count", math.MaxUint64)
	if err != nil {
		return completionMarker{}, err
	}

	return completionMarker{lockSHA, artifactCount, imageCount}, nil
}

func completionStringField(fields map[string]json.RawMessage, name string) (string, error) {
	raw, err := requiredCompletionField(fields, name)
	if err != nil {
		return "", err
	}

	return decodeCompletionString(raw)
}

func completionUintField(
	fields map[string]json.RawMessage,
	name string,
	maximum uint64,
) (uint64, error) {
	raw, err := requiredCompletionField(fields, name)
	if err != nil {
		return 0, err
	}

	return decodeCompletionUint(raw, maximum)
}

func requiredCompletionField(fields map[string]json.RawMessage, name string) (json.RawMessage, error) {
	raw, ok := fields[name]
	if !ok {
		return nil, fmt.Errorf("missing field `%s`", name)
	}

	return raw, nil
}

func decodeCompletionString(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] != '"' {
		return "", fmt.Errorf("invalid string field")
	}

	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}

	return value, nil
}

func decodeCompletionUint(raw json.RawMessage, maximum uint64) (uint64, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || strings.ContainsAny(text, "+-.eE") {
		return 0, fmt.Errorf("invalid unsigned integer field")
	}

	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil || value > maximum {
		return 0, fmt.Errorf("invalid unsigned integer field")
	}

	return value, nil
}
