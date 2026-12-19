package cache

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestOfflineArtifacts(t *testing.T) {
	b := []byte("artifact")
	h := sha256.Sum256(b)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
			h,
		),
	)

	i, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if len(i.VerifyArtifacts(root)) == 0 {
		t.Fatal("missing artifact accepted")
	}

	if err = os.MkdirAll(filepath.Join(i.Directory(root), "files"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(i.Directory(root), "files", "a"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	if problems := i.VerifyArtifacts(root); len(problems) != 0 {
		t.Fatal(problems)
	}

	if err = os.WriteFile(filepath.Join(i.Directory(root), "files", "a"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}

	if len(i.VerifyArtifacts(root)) == 0 {
		t.Fatal("bad hash accepted")
	}
}

func TestUnsafePath(t *testing.T) {
	_, err := ReadInventory(
		[]byte(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: ../escape\n    sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n",
		),
	)
	if err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestVerifyOCIGeneration(t *testing.T) {
	cfg := []byte(`{"os":"linux","architecture":"amd64"}`)
	cfgHash := sha256.Sum256(cfg)
	layer := []byte("layer")
	layerHash := sha256.Sum256(layer)
	manifest := []byte(
		fmt.Sprintf(`{"config":{"digest":"sha256:%x"},"layers":[{"digest":"sha256:%x"}]}`, cfgHash, layerHash),
	)
	manifestHash := sha256.Sum256(manifest)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\noci_images:\n  - id: image\n    cache_path: oci/image\n    reference: example/image:tag@sha256:%x\n    platform: linux/amd64\n",
			manifestHash,
		),
	)

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	dir := inv.Directory(root)
	write := func(name string, b []byte) {
		t.Helper()

		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	write("lock.json", canonical)
	write("artifacts.json", []byte(`[]`))
	write("checksums.txt", nil)
	write(
		"oci-images.json",
		[]byte(
			fmt.Sprintf(
				`[{"id":"image","cache_path":"oci/image","reference":"example/image@sha256:%x","manifest_digest":"sha256:%x","platform":"linux/amd64"}]`,
				manifestHash,
				manifestHash,
			),
		),
	)
	write(
		"complete.json",
		[]byte(fmt.Sprintf(`{"schema_version":1,"lock_sha256":%q,"artifact_count":0,"oci_image_count":1}`, inv.Digest)),
	)
	write("oci/image/oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	write("oci/image/index.json", []byte(fmt.Sprintf(`{"manifests":[{"digest":"sha256:%x"}]}`, manifestHash)))
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", manifestHash), manifest)
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", cfgHash), cfg)
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", layerHash), layer)

	if problems := inv.Verify(root); len(problems) != 0 {
		t.Fatal(problems)
	}

	opened, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	wantArm := inv.Images[0]

	wantArm.Platform = "linux/arm64"
	if err = verifyImage(opened, wantArm); err == nil || !strings.Contains(err.Error(), "platform mismatch") {
		t.Fatalf("wrong OCI platform accepted: %v", err)
	}

	if err = opened.Close(); err != nil {
		t.Fatal(err)
	}

	write(fmt.Sprintf("oci/image/blobs/sha256/%x", layerHash), []byte("corrupt"))

	problems := inv.Verify(root)

	wantProblem := fmt.Sprintf("checksum mismatch for OCI blob layer 0 for image: sha256:%x", layerHash)
	if len(problems) != 1 || !strings.Contains(problems[0], wantProblem) {
		t.Fatalf("corrupt layer problems = %v", problems)
	}
}

func TestOCIInventoryRejectsMutableTag(t *testing.T) {
	raw := []byte(
		"schema_version: 2\noci_images:\n  - id: image\n    cache_path: oci/image\n    reference: example/image:latest\n    platform: linux/amd64\n",
	)
	if _, err := ReadInventory(raw); err == nil {
		t.Fatal("tag-only image accepted")
	}
}

func TestGenerationCannotEscapeRoot(t *testing.T) {
	root := t.TempDir()

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "locks")); err != nil {
		t.Fatal(err)
	}

	inv := Inventory{Digest: "abcd", Artifacts: []Artifact{{ID: "a", CachePath: "file"}}}
	if problems := inv.VerifyArtifacts(root); len(problems) == 0 {
		t.Fatal("cache symlink escape accepted")
	}
}

func TestRejectArtifactURL(t *testing.T) {
	raw := []byte(
		"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: a\n    sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n    url: http://example.invalid/a\n",
	)
	if _, err := ReadInventory(raw); err == nil {
		t.Fatal("insecure artifact URL accepted")
	}
}

func TestPopulateFromLocalMirrorAndWarmReuse(t *testing.T) {
	b := []byte("artifact")
	h := sha256.Sum256(b)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
			h,
		),
	)

	root, mirror := t.TempDir(), t.TempDir()
	if _, err := PopulateFromDir(root, mirror, raw); err == nil {
		t.Fatal("missing mirror input accepted")
	}

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(inv.Directory(root)); !os.IsNotExist(err) {
		t.Fatal("incomplete generation published", err)
	}

	if err = os.Mkdir(filepath.Join(mirror, "files"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(mirror, "files", "a"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	dir, err := PopulateFromDir(root, mirror, raw)
	if err != nil {
		t.Fatal(err)
	}

	if p := inv.Verify(root); len(p) != 0 {
		t.Fatal(p)
	}

	if err = os.Remove(filepath.Join(mirror, "files", "a")); err != nil {
		t.Fatal(err)
	}

	again, err := PopulateFromDir(root, mirror, raw)
	if err != nil || again != dir {
		t.Fatal(again, err)
	}

	if err = os.WriteFile(filepath.Join(dir, "files", "a"), []byte("tamper"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = PopulateFromDir(root, mirror, raw); err == nil {
		t.Fatal("damaged generation reused")
	}
}

func TestPruneVerifiedGenerationsAndDryRun(t *testing.T) {
	b := []byte("artifact")
	h := sha256.Sum256(b)
	makeLock := func(tag string) []byte {
		return []byte(
			fmt.Sprintf(
				"schema_version: 2\nartifacts:\n  - id: %s\n    cache_path: a\n    sha256: %x\n    url: https://example.invalid/a\n",
				tag,
				h,
			),
		)
	}

	root, mirror := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(mirror, "a"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	old, err := PopulateFromDir(root, mirror, makeLock("old"))
	if err != nil {
		t.Fatal(err)
	}

	active, err := PopulateFromDir(root, mirror, makeLock("active"))
	if err != nil {
		t.Fatal(err)
	}

	id := filepath.Base(active)

	found, err := Prune(root, id, true)
	if err != nil || len(found) != 1 || found[0] != filepath.Base(old) {
		t.Fatal(found, err)
	}

	if _, err = os.Stat(old); err != nil {
		t.Fatal("dry-run removed generation", err)
	}

	if _, err = Prune(root, id, false); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("stale generation retained", err)
	}

	if _, err = os.Stat(active); err != nil {
		t.Fatal("active removed", err)
	}
}

func TestPrunePreservesUnknownFiles(t *testing.T) {
	b := []byte("artifact")
	h := sha256.Sum256(b)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: file\n    sha256: %x\n    url: https://example.invalid/a\n",
			h,
		),
	)

	root, mirror := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(mirror, "file"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	generation, err := PopulateFromDir(root, mirror, raw)
	if err != nil {
		t.Fatal(err)
	}

	extra := filepath.Join(generation, "user-data")
	if err = os.WriteFile(extra, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = Prune(root, strings.Repeat("a", 64), false); err == nil {
		t.Fatal("extra file did not block prune")
	}

	data, err := os.ReadFile(extra)
	if err != nil || string(data) != "preserve" {
		t.Fatal("extra file lost", err)
	}
}

func TestPruneDryRunNeverCreatesLock(t *testing.T) {
	root := t.TempDir()
	if _, err := Prune(root, strings.Repeat("a", 64), true); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("dry run wrote files", entries, err)
	}
}

func TestIsolatedWritesRejectSymlinkRoot(t *testing.T) {
	dir := t.TempDir()

	realValue := filepath.Join(dir, "real")
	if err := os.Mkdir(realValue, 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "alias")
	if err := os.Symlink(realValue, link); err != nil {
		t.Fatal(err)
	}

	if _, err := Prune(link, strings.Repeat("a", 64), false); err == nil {
		t.Fatal("symlink root accepted")
	}

	if _, err := PopulateFromDir(link, dir, []byte("schema_version: 2\n")); err == nil {
		t.Fatal("symlink root accepted for population")
	}

	entries, err := os.ReadDir(realValue)
	if err != nil || len(entries) != 0 {
		t.Fatal("symlink target changed", entries, err)
	}
}

func TestMetadataReadRejectsOversizeRatherThanTruncating(t *testing.T) {
	dir := t.TempDir()

	f, err := os.Create(filepath.Join(dir, "large.json"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = f.WriteString("{}"); err != nil {
		t.Fatal(err)
	}

	if err = f.Truncate((64 << 20) + 1); err != nil {
		t.Fatal(err)
	}

	if err = f.Close(); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})

	if _, err = readFile(root, "large.json"); err == nil {
		t.Fatal("oversized metadata accepted")
	}
}
