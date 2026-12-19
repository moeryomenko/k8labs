package cache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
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
	if info.Size() > 64<<20 {
		return nil, fmt.Errorf("%s exceeds metadata size limit", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<20 {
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

func digestBlob(r *os.Root, dir, digest string, capture bool) ([]byte, error) {
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexDigest) != 64 || strings.ToLower(hexDigest) != hexDigest {
		return nil, fmt.Errorf("invalid OCI digest")
	}
	if _, err := hex.DecodeString(hexDigest); err != nil {
		return nil, err
	}
	return readVerifiedBlob(r, dir, capture, hexDigest)
}

func readVerifiedBlob(r *os.Root, dir string, capture bool, hexDigest string) ([]byte, error) {
	blobPath := path.Join(dir, "blobs/sha256", hexDigest)
	if err := requireRegular(r, blobPath); err != nil {
		return nil, err
	}
	f, err := r.OpenFile(blobPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("OCI blob is not regular")
	}
	if capture && info.Size() > 64<<20 {
		return nil, fmt.Errorf("OCI metadata too large")
	}
	h := sha256.New()
	var buffer bytes.Buffer
	var writer io.Writer = h
	if capture {
		writer = io.MultiWriter(h, &buffer)
	}
	if _, err = io.Copy(writer, f); err != nil {
		return nil, err
	}
	if hex.EncodeToString(h.Sum(nil)) != hexDigest {
		return nil, fmt.Errorf("OCI blob digest mismatch")
	}
	b := buffer.Bytes()
	return b, nil
}

func verifyImage(r *os.Root, im Image) error {
	var marker map[string]string
	if err := readJSON(r, path.Join(im.CachePath, "oci-layout"), &marker); err != nil {
		return err
	}
	if len(marker) != 1 || marker["imageLayoutVersion"] != "1.0.0" {
		return fmt.Errorf("invalid OCI layout marker")
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := readJSON(r, path.Join(im.CachePath, "index.json"), &index); err != nil {
		return err
	}
	if len(index.Manifests) != 1 {
		return fmt.Errorf("expected one OCI manifest")
	}
	_, want, ok := strings.Cut(im.Reference, "@")
	if !ok || index.Manifests[0].Digest != want {
		return fmt.Errorf("OCI manifest differs from lock")
	}
	return verifyImageManifest(r, im, want)
}

func verifyImageManifest(r *os.Root, im Image, want string) error {
	blob, err := digestBlob(r, im.CachePath, want, true)
	if err != nil {
		return err
	}
	var manifest struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(blob, &manifest); err != nil {
		return err
	}
	cfg, err := digestBlob(r, im.CachePath, manifest.Config.Digest, true)
	if err != nil {
		return err
	}
	for _, l := range manifest.Layers {
		if _, err = digestBlob(r, im.CachePath, l.Digest, false); err != nil {
			return err
		}
	}
	var platform struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	}
	if err := json.Unmarshal(cfg, &platform); err != nil {
		return err
	}
	if platform.OS+"/"+platform.Architecture != im.Platform {
		return fmt.Errorf("OCI platform mismatch")
	}
	return nil
}

// Verify checks generation metadata, artifact hashes and OCI blob identities.
func (i Inventory) Verify(root string) []string {
	problems := i.VerifyArtifacts(root)
	outer, err := os.OpenRoot(root)
	if err != nil {
		return problems
	}
	defer func() { _ = outer.Close() }()
	r, err := outer.OpenRoot(path.Join("locks", i.Digest))
	if err != nil {
		return problems
	}
	defer func() { _ = r.Close() }()
	problems = verifyInventoryMetadata(i, problems, r)
	expectedI := make([]imageEntry, 0, len(i.Images))
	for _, im := range i.Images {
		ref, digest, _ := strings.Cut(im.Reference, "@")
		slash := strings.LastIndex(ref, "/")
		if tag := strings.LastIndex(ref, ":"); tag > slash {
			ref = ref[:tag]
		}
		expectedI = append(expectedI, imageEntry{im.ID, im.CachePath, ref + "@" + digest, digest, im.Platform})
		if err = verifyImage(r, im); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", im.ID, err))
		}
	}
	return verifyImageIndex(i, problems, r, expectedI)
}

func verifyInventoryMetadata(i Inventory, problems []string, r *os.Root) []string {
	problems = verifyLockMetadata(i.Digest, problems, r)
	problems = verifyArtifactsMetadata(i, problems, r)
	return verifyChecksumsMetadata(i, problems, r)
}

func verifyLockMetadata(digest string, problems []string, r *os.Root) []string {
	lockBytes, err := readFile(r, "lock.json")
	if err != nil {
		return append(problems, fmt.Sprintf("invalid lock.json: %v", err))
	}
	sum := sha256.Sum256(lockBytes)
	if hex.EncodeToString(sum[:]) != digest {
		return append(problems, "invalid lock.json: lock digest mismatch")
	}
	return problems
}

func verifyArtifactsMetadata(i Inventory, problems []string, r *os.Root) []string {
	expectedA := make([]artifactEntry, 0, len(i.Artifacts))
	for _, a := range i.Artifacts {
		expectedA = append(expectedA, artifactEntry(a))
	}
	var artifacts any
	if err := readJSON(r, "artifacts.json", &artifacts); err != nil {
		return append(problems, fmt.Sprintf("invalid artifacts.json: %v", err))
	}
	if !inventoryJSONMatches(artifacts, expectedA) {
		return append(problems, "artifacts.json does not match lock")
	}
	return problems
}

func verifyChecksumsMetadata(i Inventory, problems []string, r *os.Root) []string {
	var checks bytes.Buffer
	for _, a := range i.Artifacts {
		fmt.Fprintf(&checks, "%s  %s\n", a.SHA256, a.CachePath)
	}
	actualChecks, err := readFile(r, "checksums.txt")
	if err != nil {
		return append(problems, fmt.Sprintf("invalid checksums.txt: %v", err))
	}
	if !bytes.Equal(actualChecks, checks.Bytes()) {
		return append(problems, "checksums.txt does not match lock")
	}
	return problems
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

func verifyImageIndex(i Inventory, problems []string, r *os.Root, expectedI []imageEntry) []string {
	var images any
	if err := readJSON(r, "oci-images.json", &images); err != nil {
		problems = append(problems, fmt.Sprintf("invalid oci-images.json: %v", err))
	} else if !inventoryJSONMatches(images, expectedI) {
		problems = append(problems, "oci-images.json does not match lock")
	}
	return verifyCompletionMarker(i, problems, r)
}

func verifyCompletionMarker(i Inventory, problems []string, r *os.Root) []string {
	var marker struct {
		SchemaVersion int    `json:"schema_version"`
		LockSHA       string `json:"lock_sha256"`
		ArtifactCount int    `json:"artifact_count"`
		ImageCount    int    `json:"oci_image_count"`
	}
	if err := readJSON(r, "complete.json", &marker); err != nil {
		return append(problems, fmt.Sprintf("invalid complete.json: %v", err))
	}
	if marker.SchemaVersion != 1 ||
		marker.LockSHA != i.Digest ||
		marker.ArtifactCount != len(i.Artifacts) ||
		marker.ImageCount != len(i.Images) {
		problems = append(problems, "invalid completion marker")
	}
	return problems
}
