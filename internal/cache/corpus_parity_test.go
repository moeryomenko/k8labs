package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestCompletionMarkerSchemaSemantics(t *testing.T) {
	for _, schema := range []string{"0", "2"} {
		t.Run("accepts schema "+schema, func(t *testing.T) {
			fixture := legacyPopulatedFixture(t)
			path := filepath.Join(fixture.directory, completeMetadata)

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			updated := strings.Replace(string(data), `"schema_version":1`, `"schema_version":`+schema, 1)
			if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
				t.Fatal(err)
			}

			if problems := fixture.inv.Verify(fixture.root); len(problems) != 0 {
				t.Fatalf("problems = %v", problems)
			}
		})
	}

	invalid := map[string]string{
		"null schema":    `{"schema_version":null,"lock_sha256":"%s","artifact_count":2,"oci_image_count":1}`,
		"missing schema": `{"lock_sha256":"%s","artifact_count":2,"oci_image_count":1}`,
		"negative count": `{"schema_version":1,"lock_sha256":"%s","artifact_count":-1,"oci_image_count":1}`,
		"float count":    `{"schema_version":1,"lock_sha256":"%s","artifact_count":1.0,"oci_image_count":1}`,
		"string count":   `{"schema_version":1,"lock_sha256":"%s","artifact_count":"1","oci_image_count":1}`,
		"array marker":   `[]`,
		"null marker":    `null`,
	}
	for name, template := range invalid {
		t.Run(name, func(t *testing.T) {
			fixture := legacyPopulatedFixture(t)

			body := template
			if strings.Contains(template, "%s") {
				body = fmt.Sprintf(template, fixture.inv.Digest)
			}

			path := filepath.Join(fixture.directory, completeMetadata)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			problems := fixture.inv.Verify(fixture.root)
			if !containsProblem(problems, "invalid complete.json") {
				t.Fatalf("problems = %v", problems)
			}
		})
	}
}

func TestVerifyGenerationENOTDIRIsMissingDirectory(t *testing.T) {
	fixture := legacyPopulatedFixture(t)
	if err := os.RemoveAll(fixture.directory); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(fixture.directory, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := []string{"cache directory is missing: " + fixture.directory}
	if problems := fixture.inv.Verify(fixture.root); !slices.Equal(problems, want) {
		t.Fatalf("problems = %v, want %v", problems, want)
	}
}

func TestVerifyReadErrorsMatchLegacy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced for root")
	}

	t.Run("unreadable artifact", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)

		path := filepath.Join(fixture.directory, "manifests", "a.yaml")
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}

		problems, err := fixture.inv.VerifyDetailed(fixture.root)

		want := "failed to read " + path + "\n  caused by: Permission denied (os error 13)"
		if err == nil || err.Error() != want || len(problems) != 0 {
			t.Fatalf("problems = %v err = %v, want %q", problems, err, want)
		}
	})

	t.Run("unreadable checksums", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)

		path := filepath.Join(fixture.directory, checksumsMetadata)
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}

		problems, err := fixture.inv.VerifyDetailed(fixture.root)

		want := "failed to read " + path + "\n  caused by: Permission denied (os error 13)"
		if err == nil || err.Error() != want || len(problems) != 0 {
			t.Fatalf("problems = %v err = %v, want %q", problems, err, want)
		}
	})

	t.Run("unreadable metadata", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)

		path := filepath.Join(fixture.directory, lockMetadata)
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}

		problems, err := fixture.inv.VerifyDetailed(fixture.root)
		if err != nil || !containsProblem(problems, "invalid lock.json: Permission denied (os error 13)") {
			t.Fatalf("problems = %v err = %v", problems, err)
		}
	})

	t.Run("unreadable OCI blob", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		manifestPath := filepath.Join(fixture.layoutDir, "blobs", "sha256", fixture.manifestHash)

		data, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}

		var manifest struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
		if err = json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}

		configHash := strings.TrimPrefix(manifest.Config.Digest, "sha256:")

		configPath := filepath.Join(fixture.layoutDir, "blobs", "sha256", configHash)
		if err = os.Chmod(configPath, 0o000); err != nil {
			t.Fatal(err)
		}

		problems, err := fixture.inv.VerifyDetailed(fixture.root)

		want := fmt.Sprintf(
			"checksum mismatch for OCI blob config %s: %s (failed to read %s)",
			legacyKindNodeID,
			manifest.Config.Digest,
			configPath,
		)
		if err != nil || !slices.Equal(problems, []string{want}) {
			t.Fatalf("problems = %v err = %v, want [%q]", problems, err, want)
		}
	})
}

func TestReadInventoryValidationMessagesMatchLegacy(t *testing.T) {
	const artifactPathLine = "cache_path: files/a"

	artifactHash := strings.Repeat("a", 64)
	imageHash := strings.Repeat("b", 64)
	base := fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: files/a
    sha256: %s
    url: https://example.invalid/a
oci_images:
  - id: image
    cache_path: oci/image
    reference: "example/image@sha256:%s"
    platform: linux/amd64
`, artifactHash, imageHash)

	if _, err := ReadInventory([]byte(base)); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		old    string
		new    string
		wanted string
	}{
		{"artifact id", "id: a", `id: " "`, "lock.artifacts[0].id must be a non-empty string"},
		{
			"artifact empty path",
			artifactPathLine,
			`cache_path: ""`,
			"lock.artifacts[0].cache_path must be a non-empty relative path",
		},
		{"artifact dot path", artifactPathLine, `cache_path: "."`, "lock.artifacts[0].cache_path must stay inside the cache"},
		{
			"artifact parent path",
			artifactPathLine,
			`cache_path: "../escape"`,
			"lock.artifacts[0].cache_path must stay inside the cache",
		},
		{
			"artifact digest",
			"sha256: " + artifactHash,
			"sha256: abc",
			"lock.artifacts[0].sha256 must be a hexadecimal SHA-256 digest",
		},
		{"artifact URL", "https://example.invalid/a", "http://example.invalid/a", "lock.artifacts[0].url must use HTTPS"},
		{"image id", "id: image", `id: " "`, "lock.oci_images[0].id must be a non-empty string"},
		{
			"image dot path",
			"cache_path: oci/image",
			`cache_path: "."`,
			"lock.oci_images[0].cache_path must stay inside the cache",
		},
		{
			"duplicate cache path",
			"cache_path: oci/image",
			artifactPathLine,
			"lock.oci_images[0].cache_path duplicates another cache path",
		},
		{
			"missing image digest",
			`"example/image@sha256:` + imageHash + `"`,
			`"example/image"`,
			"lock.oci_images[0].reference must be pinned by a sha256 digest",
		},
		{
			"empty image repository",
			`"example/image@sha256:`,
			`"@sha256:`,
			"lock.oci_images[0].reference must be pinned by a sha256 digest",
		},
		{
			"bad image digest",
			"@sha256:" + imageHash,
			"@sha256:abc",
			"lock.oci_images[0].reference must end with a full sha256 digest",
		},
		{
			"bad image platform",
			"platform: linux/amd64",
			"platform: linux",
			"lock.oci_images[0].platform must be OS/architecture",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(base, tc.old, tc.new, 1)
			if raw == base {
				t.Fatal("mutation did not apply")
			}

			_, err := ReadInventory([]byte(raw))
			if err == nil || err.Error() != tc.wanted {
				t.Fatalf("error = %v, want %q", err, tc.wanted)
			}
		})
	}
}

func TestOCIManifestNonObjectReportsNoConfigDescriptor(t *testing.T) {
	manifest := []byte("[]")
	manifestHex := sha256Hex(manifest)
	manifestDigest := "sha256:" + manifestHex
	raw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: image
    cache_path: oci/image
    reference: example/image@%s
    platform: linux/amd64
`, manifestDigest))

	inv, err := ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	generation := inv.Directory(root)
	writeGenerationFile(t, generation, "lock.json", canonical)

	artifacts, err := json.Marshal(artifactEntries(inv.Artifacts))
	if err != nil {
		t.Fatal(err)
	}

	writeGenerationFile(t, generation, artifactsMetadata, append(artifacts, '\n'))

	images, err := json.Marshal(imageEntries(inv.Images))
	if err != nil {
		t.Fatal(err)
	}

	writeGenerationFile(t, generation, ociMetadata, append(images, '\n'))
	writeGenerationFile(t, generation, checksumsMetadata, nil)

	complete := fmt.Sprintf(
		`{"schema_version":1,"lock_sha256":%q,"artifact_count":0,"oci_image_count":1}`+"\n",
		inv.Digest,
	)
	writeGenerationFile(t, generation, completeMetadata, []byte(complete))

	layout := filepath.Join(generation, "oci", "image")
	writeGenerationFile(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	writeGenerationFile(t, layout, "index.json", []byte(fmt.Sprintf(
		`{"manifests":[{"digest":%q}]}`,
		manifestDigest,
	)))
	writeGenerationFile(t, layout, filepath.Join("blobs", "sha256", manifestHex), manifest)

	problems := inv.Verify(root)

	want := []string{"OCI manifest for image has no config descriptor"}
	if !slices.Equal(problems, want) {
		t.Fatalf("problems = %v, want %v", problems, want)
	}
}

func writeGenerationFile(t *testing.T, base, rel string, data []byte) {
	t.Helper()

	path := filepath.Join(base, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
