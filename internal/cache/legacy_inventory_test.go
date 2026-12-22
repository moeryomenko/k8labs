package cache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestLegacyLockDigestMatchesFrozenToolchain(t *testing.T) {
	raw := legacyRepositoryLock(t)

	digest, err := lockfile.Digest(raw)
	if err != nil {
		t.Fatal(err)
	}

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	const want = "0f5c97b454c9570302637425f0c5b8c125fc704e6ef8ea8a27ef4d971fe8c360"
	if digest != want || inv.Digest != want {
		t.Fatalf("digests lockfile=%s inventory=%s, want %s", digest, inv.Digest, want)
	}
}

func TestLegacyEmptyInventoryIsAccepted(t *testing.T) {
	raw := []byte("schema_version: 2\nartifacts: []\noci_images: []\n")

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	digest, err := lockfile.Digest(raw)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Digest != digest || len(inv.Artifacts) != 0 || len(inv.Images) != 0 {
		t.Fatalf("inventory = %+v, want empty digest %s", inv, digest)
	}
}

func TestLegacyCacheDirectoryIsLockKeyedUnderLocks(t *testing.T) {
	inv, err := ReadInventory(legacyRepositoryLock(t))
	if err != nil {
		t.Fatal(err)
	}

	root := "/var/cache/k8labs"

	want := filepath.Join(root, "locks", inv.Digest)
	if got := inv.Directory(root); got != want {
		t.Fatalf("Directory(%q) = %q, want %q", root, got, want)
	}
}

func TestLegacyArtifactInventoryCoversBootstrapOnly(t *testing.T) {
	inv, err := ReadInventory(legacyRepositoryLock(t))
	if err != nil {
		t.Fatal(err)
	}

	wantIDs := []string{
		"cluster-api-hypervisor-v0.3.24-source",
		"cert-manager-v1.21.2-manifest",
		"cluster-api-v1.14.2-core-components",
	}
	if len(inv.Artifacts) != len(wantIDs) {
		t.Fatalf("artifacts = %d, want %d: %+v", len(inv.Artifacts), len(wantIDs), inv.Artifacts)
	}

	for index, wantID := range wantIDs {
		if inv.Artifacts[index].ID != wantID {
			t.Fatalf("artifact[%d].id = %q, want %q", index, inv.Artifacts[index].ID, wantID)
		}

		if strings.HasPrefix(inv.Artifacts[index].CachePath, "guest/") {
			t.Fatalf("guest upgrade artifact leaked into bootstrap inventory: %+v", inv.Artifacts[index])
		}
	}

	if inv.Artifacts[1].CachePath != "manifests/cert-manager-v1.21.2.yaml" {
		t.Fatalf("artifact cache path = %q", inv.Artifacts[1].CachePath)
	}

	for _, guestID := range []string{"crun-1.29.1", "kubelet-v1.37.0", "etcd-v3.5.34"} {
		for _, item := range inv.Artifacts {
			if item.ID == guestID {
				t.Fatalf("guest artifact %q included in bootstrap inventory", guestID)
			}
		}
	}
}

func TestLegacyOCIInventoryStripsTagsAndPinsDigests(t *testing.T) {
	inv, err := ReadInventory(legacyRepositoryLock(t))
	if err != nil {
		t.Fatal(err)
	}

	if len(inv.Images) != 3 {
		t.Fatalf("images = %d, want 3", len(inv.Images))
	}

	wantFirst := legacyKindestRepo + "@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
	if inv.Images[0].Reference != wantFirst {
		t.Fatalf("first reference = %q, want %q", inv.Images[0].Reference, wantFirst)
	}

	if inv.Images[0].OS() != legacyLinuxOS || inv.Images[0].Architecture() != legacyArchitecture {
		t.Fatalf("platform split = %q/%q", inv.Images[0].OS(), inv.Images[0].Architecture())
	}

	if inv.Images[0].Platform != legacyPlatform {
		t.Fatalf("platform = %q", inv.Images[0].Platform)
	}

	wantSecond := "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:bacfd2b33a035cbce4805e8392ceff586e62b69427f803faa057eadf784e51e1"
	if inv.Images[1].Reference != wantSecond {
		t.Fatalf("second reference = %q, want %q", inv.Images[1].Reference, wantSecond)
	}

	if strings.Contains(inv.Images[1].Reference, ":v1.37.0") {
		t.Fatalf("tag retained in normalized reference: %q", inv.Images[1].Reference)
	}
}

func TestLegacyNormalizedImageReferenceKeepsRegistryPort(t *testing.T) {
	digest := strings.Repeat("a", 64)
	raw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: image
    cache_path: oci/image
    reference: "registry.example.com:5000/team/app:v1@sha256:%s"
    platform: linux/amd64
`, digest))

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	want := "registry.example.com:5000/team/app@sha256:" + digest
	if inv.Images[0].Reference != want {
		t.Fatalf("reference = %q, want %q", inv.Images[0].Reference, want)
	}
}

func TestLegacyInventoryRejectsInvalidImagesAndPlatforms(t *testing.T) {
	digest := strings.Repeat("a", 64)

	cases := []struct {
		name      string
		reference string
		platform  string
	}{
		{name: "empty repository", reference: "@sha256:" + digest, platform: legacyPlatform},
		{name: "mutable tag", reference: legacyExampleRepo + ":latest", platform: legacyPlatform},
		{
			name:      "uppercase digest",
			reference: legacyExampleRepo + "@sha256:" + strings.ToUpper(digest),
			platform:  legacyPlatform,
		},
		{name: "missing platform slash", reference: legacyExampleRepo + "@sha256:" + digest, platform: "linux"},
		{name: "empty architecture", reference: legacyExampleRepo + "@sha256:" + digest, platform: "linux/"},
		{name: "empty os", reference: legacyExampleRepo + "@sha256:" + digest, platform: "/amd64"},
		{name: "extra platform part", reference: legacyExampleRepo + "@sha256:" + digest, platform: "linux/amd64/v8"},
		{name: "whitespace id", reference: legacyExampleRepo + "@sha256:" + digest, platform: legacyPlatform},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "image"
			if tc.name == "whitespace id" {
				id = "   "
			}

			raw := []byte(fmt.Sprintf(
				"schema_version: 2\noci_images:\n  - id: %q\n    cache_path: oci/image\n    reference: %q\n    platform: %q\n",
				id,
				tc.reference,
				tc.platform,
			))
			if _, err := ReadInventory(raw); err == nil {
				t.Fatalf("invalid image accepted: %+v", tc)
			}
		})
	}
}

func TestLegacyDigestValidationRejectsNonLowercaseHex(t *testing.T) {
	valid := strings.Repeat("a", 64)

	cases := []struct {
		name   string
		digest string
		ok     bool
	}{
		{name: "valid", digest: valid, ok: true},
		{name: "uppercase", digest: strings.ToUpper(valid), ok: false},
		{name: "short", digest: valid[:63], ok: false},
		{name: "nonhex", digest: strings.Repeat("g", 64), ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(
				"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: files/a\n    sha256: %q\n    url: https://example.invalid/a\n",
				tc.digest,
			))

			_, err := ReadInventory(raw)
			if (err == nil) != tc.ok {
				t.Fatalf("ReadInventory error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestLegacyUnsafeCachePathsAreRejected(t *testing.T) {
	unsafe := []string{
		"", ".", "..", " ", "../escape", "/etc/passwd", "a/../b", "a/./b", "a//b", "a/",
		lockMetadata, artifactsMetadata, ociMetadata, checksumsMetadata, completeMetadata,
	}
	for _, path := range unsafe {
		if safePath(path) {
			t.Fatalf("unsafe path %q accepted", path)
		}
	}

	for _, path := range []string{"manifests/a.yaml", "nested/b.bin", "oci/image"} {
		if !safePath(path) {
			t.Fatalf("safe path %q rejected", path)
		}
	}

	digest := strings.Repeat("a", 64)

	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: "a/../b"
    sha256: %s
    url: https://example.invalid/a
`, digest))
	if _, err := ReadInventory(raw); err == nil {
		t.Fatal("traversal artifact path accepted")
	}

	imageRaw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: image
    cache_path: "oci/../escape"
    reference: "example/image@sha256:%s"
    platform: linux/amd64
`, digest))
	if _, err := ReadInventory(imageRaw); err == nil {
		t.Fatal("traversal image path accepted")
	}
}

func TestLegacyStripTagAndPlatformParsing(t *testing.T) {
	tags := []struct {
		input string
		want  string
	}{
		{legacyKindestRepo + ":v1.0", legacyKindestRepo},
		{legacyKindestRepo, legacyKindestRepo},
		{legacyBusyboxRepo, legacyBusyboxRepo},
		{legacyBusyboxRepo + ":1", legacyBusyboxRepo},
		{"registry.example.com:5000/team/app:v1", "registry.example.com:5000/team/app"},
		{"ghcr.io/a/b", "ghcr.io/a/b"},
	}
	for _, tc := range tags {
		if got := stripImageTag(tc.input); got != tc.want {
			t.Fatalf("stripImageTag(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	image := Image{Platform: legacyPlatform}
	if image.OS() != legacyLinuxOS || image.Architecture() != legacyArchitecture {
		t.Fatalf("platform split = %q/%q", image.OS(), image.Architecture())
	}

	defensive := Image{Platform: "linux"}
	if defensive.OS() != "" || defensive.Architecture() != "" {
		t.Fatalf("defensive platform split = %q/%q", defensive.OS(), defensive.Architecture())
	}

	if !validPlatform(legacyPlatform) || validPlatform("linux") || validPlatform("linux/amd64/v8") ||
		validPlatform("/amd64") {
		t.Fatal("platform validation mismatch")
	}
}

func TestLegacyArtifactHashingReadsTheWholeFile(t *testing.T) {
	payload := make([]byte, (1<<20)+17)
	for index := range payload {
		payload[index] = byte(index % 251)
	}

	digest := sha256Hex(payload)
	raw := []byte(fmt.Sprintf(
		"schema_version: 2\nartifacts:\n  - id: large\n    cache_path: files/large.bin\n    sha256: %q\n    url: https://example.invalid/large\n",
		digest,
	))

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	legacyWriteFile(t, inv.Directory(root), "files/large.bin", payload)

	if problems := inv.VerifyArtifacts(root); len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}

	payload[len(payload)-1] ^= 0xff
	legacyWriteFile(t, inv.Directory(root), "files/large.bin", payload)

	if problems := inv.VerifyArtifacts(root); len(problems) != 1 ||
		!strings.Contains(problems[0], "checksum mismatch: large") {
		t.Fatalf("tampered tail problems = %v", problems)
	}
}

func TestLegacyLocalMirrorRejectsMismatchedBody(t *testing.T) {
	root, mirror, lock := offlineFixture(t)
	legacyWriteFile(t, mirror, "files/a", []byte("tampered"))

	if _, err := PopulateContext(context.Background(), root, mirror, lock); err == nil ||
		!strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %v", err)
	}

	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("mismatched mirror created root: %v", err)
	}
}

func TestLegacySHA256HelpersAgree(t *testing.T) {
	if got := sha256Hex(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty hash = %s", got)
	}

	if got := sha256Hex([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("abc hash = %s", got)
	}

	if !isSHA256("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad") {
		t.Fatal("valid digest rejected")
	}

	if isSHA256("BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD") || isSHA256("abc") {
		t.Fatal("invalid digest accepted")
	}
}

func TestLegacyReadInventoryRejectsReservedImagePaths(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, path := range []string{".", lockMetadata, artifactsMetadata, ociMetadata, checksumsMetadata, completeMetadata} {
		raw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: image
    cache_path: %q
    reference: "example/image@sha256:%s"
    platform: linux/amd64
`, path, digest))
		if _, err := ReadInventory(raw); err == nil {
			t.Fatalf("reserved image path %q accepted", path)
		}
	}
}
