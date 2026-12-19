package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestLegacyLocalPopulationWritesCanonicalMetadata(t *testing.T) {
	fixture := legacyPopulatedFixture(t)

	if fixture.directory != fixture.inv.Directory(fixture.root) {
		t.Fatalf("directory = %q, want %q", fixture.directory, fixture.inv.Directory(fixture.root))
	}

	name := filepath.Base(fixture.directory)
	if len(name) != 64 || strings.ToLower(name) != name {
		t.Fatalf("generation name = %q, want 64 lowercase hex characters", name)
	}

	canonical, err := lockfile.Canonical(fixture.raw)
	if err != nil {
		t.Fatal(err)
	}

	lockData := legacyReadGenerationFile(t, fixture.directory, lockMetadata)
	if !bytes.Equal(lockData, canonical) {
		t.Fatal("lock.json is not the canonical lock rendering")
	}

	artifactsData := legacyReadGenerationFile(t, fixture.directory, artifactsMetadata)
	if !strings.HasSuffix(string(artifactsData), "]\n") || !strings.Contains(string(artifactsData), `"id": "a"`) {
		t.Fatalf("artifacts.json is not indented newline-terminated JSON:\n%s", artifactsData)
	}

	var artifacts []artifactEntry
	if err := json.Unmarshal(artifactsData, &artifacts); err != nil {
		t.Fatal(err)
	}

	if len(artifacts) != len(fixture.inv.Artifacts) || artifacts[0].ID != "a" {
		t.Fatalf("artifacts.json = %+v", artifacts)
	}

	imagesData := legacyReadGenerationFile(t, fixture.directory, ociMetadata)
	if !strings.HasSuffix(string(imagesData), "]\n") || !strings.Contains(string(imagesData), `"id": "kind-node"`) {
		t.Fatalf("oci-images.json is not indented newline-terminated JSON:\n%s", imagesData)
	}

	if !strings.Contains(string(imagesData), `"reference": "kindest/node@sha256:`) ||
		strings.Contains(string(imagesData), ":v1.37.0@sha256:") {
		t.Fatalf("oci-images.json reference was not normalized:\n%s", imagesData)
	}

	var images []imageEntry
	if err := json.Unmarshal(imagesData, &images); err != nil {
		t.Fatal(err)
	}

	if len(images) != 1 || images[0].ManifestDigest != "sha256:"+fixture.manifestHash ||
		images[0].Reference != fixture.inv.Images[0].Reference {
		t.Fatalf("oci-images.json = %+v", images)
	}

	checksums := string(legacyReadGenerationFile(t, fixture.directory, checksumsMetadata))

	wantChecksums := fmt.Sprintf(
		"%s  manifests/a.yaml\n%s  nested/b.bin\n",
		sha256Hex([]byte("body-a")),
		sha256Hex([]byte("body-b")),
	)
	if checksums != wantChecksums {
		t.Fatalf("checksums.txt = %q, want %q", checksums, wantChecksums)
	}

	completeData := legacyReadGenerationFile(t, fixture.directory, completeMetadata)
	if !strings.HasSuffix(string(completeData), "}\n") ||
		!strings.Contains(string(completeData), `"schema_version": 1`) {
		t.Fatalf("complete.json is not indented newline-terminated JSON:\n%s", completeData)
	}

	var complete struct {
		SchemaVersion int    `json:"schema_version"`
		LockSHA       string `json:"lock_sha256"`
		ArtifactCount int    `json:"artifact_count"`
		ImageCount    int    `json:"oci_image_count"`
	}
	if err := json.Unmarshal(completeData, &complete); err != nil {
		t.Fatal(err)
	}

	if complete.SchemaVersion != 1 || complete.LockSHA != fixture.inv.Digest ||
		complete.ArtifactCount != 2 || complete.ImageCount != 1 {
		t.Fatalf("complete.json = %+v", complete)
	}

	for _, rel := range []string{
		"manifests/a.yaml", "nested/b.bin", "oci/kind-node/oci-layout",
		"oci/kind-node/index.json", "oci/kind-node/blobs/sha256/" + fixture.manifestHash,
	} {
		if _, err := os.Stat(filepath.Join(fixture.directory, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}

	entries, err := os.ReadDir(fixture.root)
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".populate-") {
			t.Fatalf("stale work directory left behind: %s", entry.Name())
		}
	}
}

func TestLegacyPopulationCommitsMetadataAfterVerification(t *testing.T) {
	fixture := legacyPopulatedFixture(t)
	before := cacheTreeState(t, fixture.directory)

	again, err := PopulateFromDir(fixture.root, fixture.mirror, fixture.raw)
	if err != nil || again != fixture.directory {
		t.Fatalf("warm reuse = %q, %v", again, err)
	}

	if after := cacheTreeState(t, fixture.directory); !treeSame(before, after) {
		t.Fatal("warm reuse modified a verified generation")
	}
}

func TestLegacyPruneEmptyExistingRootIsNoOpWithoutLease(t *testing.T) {
	root := t.TempDir()
	for _, dry := range []bool{true, false} {
		removed, err := PruneContext(context.Background(), root, strings.Repeat("a", 64), dry)
		if err != nil || len(removed) != 0 {
			t.Fatalf("dry=%v removed=%v err=%v", dry, removed, err)
		}

		entries, readErr := os.ReadDir(root)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("dry=%v prune created entries %v: %v", dry, entries, readErr)
		}
	}
}

func TestLegacyPruneVerifiedGenerations(t *testing.T) {
	parent := t.TempDir()
	root, mirror := filepath.Join(parent, "cache"), filepath.Join(parent, "mirror")
	data := []byte("artifact")
	legacyWriteFile(t, mirror, "files/a", data)

	makeLock := func(id string) []byte {
		return []byte(
			"schema_version: 2\nartifacts:\n  - id: " + id + "\n    cache_path: files/a\n    sha256: " +
				sha256Hex(data) + "\n    url: https://example.invalid/a\n",
		)
	}

	old, err := PopulateFromDir(root, mirror, makeLock("old"))
	if err != nil {
		t.Fatal(err)
	}

	active, err := PopulateFromDir(root, mirror, makeLock("active"))
	if err != nil {
		t.Fatal(err)
	}

	removed, err := Prune(root, filepath.Base(active), false)
	if err != nil || len(removed) != 1 || removed[0] != filepath.Base(old) {
		t.Fatalf("removed=%v err=%v, want [%s]", removed, err, filepath.Base(old))
	}

	if _, err := os.Stat(active); err != nil {
		t.Fatalf("active generation removed: %v", err)
	}

	if removedAgain, err := Prune(root, filepath.Base(active), false); err != nil || len(removedAgain) != 0 {
		t.Fatalf("second prune removed=%v err=%v", removedAgain, err)
	}
}

func legacyReadGenerationFile(t *testing.T, directory, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(directory, name))
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func treeSame(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}

	for key, value := range left {
		if right[key] != value {
			return false
		}
	}

	return true
}
