package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	legacyKindNodeID   = "kind-node"
	legacyLayoutPath   = "layout"
	legacyPlatform     = "linux/amd64"
	legacyLinuxOS      = "linux"
	legacyArchitecture = "amd64"
	legacyKindestRepo  = "kindest/node"
	legacyExampleRepo  = "example/image"
	legacyBusyboxRepo  = "busybox"
)

func legacyRepositoryLock(t *testing.T) []byte {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("..", "..", "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func legacyWriteFile(t *testing.T, base, name string, data []byte) {
	t.Helper()

	path := filepath.Join(base, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func legacyWriteBlob(t *testing.T, layout string, data []byte) string {
	t.Helper()

	digest := sha256Hex(data)
	legacyWriteFile(t, layout, "blobs/sha256/"+digest, data)

	return "sha256:" + digest
}

func legacyBuildLayout(t *testing.T, layout, platform string) string {
	t.Helper()

	osName, arch, ok := strings.Cut(platform, "/")
	if !ok {
		osName, arch = platform, platform
	}

	config := []byte(fmt.Sprintf(`{"os":%q,"architecture":%q}`, osName, arch))
	layerDigest := legacyWriteBlob(t, layout, []byte("layer-bytes"))
	configDigest := legacyWriteBlob(t, layout, config)
	manifest := []byte(fmt.Sprintf(
		`{"config":{"digest":%q},"layers":[{"digest":%q}]}`,
		configDigest,
		layerDigest,
	))
	manifestDigest := legacyWriteBlob(t, layout, manifest)
	index := []byte(fmt.Sprintf(`{"manifests":[{"digest":%q}]}`, manifestDigest))
	legacyWriteFile(t, layout, "index.json", index)
	legacyWriteFile(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))

	return manifestDigest
}

type legacyFixture struct {
	raw          []byte
	inv          Inventory
	root         string
	mirror       string
	directory    string
	layoutDir    string
	manifestHash string
}

func legacyPopulatedFixture(t *testing.T) legacyFixture {
	t.Helper()

	parent := t.TempDir()
	root := filepath.Join(parent, "cache")
	mirror := filepath.Join(parent, "mirror")
	layoutDir := filepath.Join(mirror, "oci", legacyKindNodeID)
	manifestDigest := legacyBuildLayout(t, layoutDir, legacyPlatform)

	payloadA := []byte("body-a")
	payloadB := []byte("body-b")

	legacyWriteFile(t, mirror, "manifests/a.yaml", payloadA)
	legacyWriteFile(t, mirror, "nested/b.bin", payloadB)

	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: manifests/a.yaml
    sha256: %q
    url: https://example.com/a
  - id: b
    cache_path: nested/b.bin
    sha256: %q
    url: https://example.com/b
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: "kindest/node:v1.37.0@sha256:%s"
    platform: linux/amd64
`, sha256Hex(payloadA), sha256Hex(payloadB), strings.TrimPrefix(manifestDigest, "sha256:")))

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	directory, err := PopulateFromDir(root, mirror, raw)
	if err != nil {
		t.Fatal(err)
	}

	return legacyFixture{
		raw:          raw,
		inv:          inv,
		root:         root,
		mirror:       mirror,
		directory:    directory,
		layoutDir:    filepath.Join(directory, "oci", legacyKindNodeID),
		manifestHash: strings.TrimPrefix(manifestDigest, "sha256:"),
	}
}

func legacyLayoutProblems(t *testing.T, root string, im Image) []string {
	t.Helper()

	opened, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	problems := validateImageLayout(opened, im, nil)
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	return problems
}
