package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLegacyCompleteGenerationVerifies(t *testing.T) {
	fixture := legacyPopulatedFixture(t)

	if problems := fixture.inv.Verify(fixture.root); len(problems) != 0 {
		t.Fatalf("valid generation problems = %v", problems)
	}

	if problems := fixture.inv.VerifyArtifacts(fixture.root); len(problems) != 0 {
		t.Fatalf("valid artifact problems = %v", problems)
	}

	opened, err := os.OpenRoot(fixture.directory)
	if err != nil {
		t.Fatal(err)
	}

	problems := validateImageLayout(opened, fixture.inv.Images[0], nil)
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	if len(problems) != 0 {
		t.Fatalf("valid layout problems = %v", problems)
	}
}

func TestLegacyMissingGenerationIsReported(t *testing.T) {
	fixture := legacyPopulatedFixture(t)
	digest := strings.Repeat("0", 64)
	inv := Inventory{Digest: digest}

	cases := []struct {
		name string
		root string
	}{
		{name: "existing root", root: t.TempDir()},
		{name: "missing root", root: filepath.Join(t.TempDir(), "missing")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := "cache directory is missing: " + filepath.Join(tc.root, "locks", digest)

			problems := inv.Verify(tc.root)
			if !slices.Equal(problems, []string{want}) {
				t.Fatalf("problems = %v, want [%q]", problems, want)
			}
		})
	}

	if problems := fixture.inv.Verify(filepath.Join(t.TempDir(), "absent")); len(problems) != 1 ||
		!strings.Contains(problems[0], "cache directory is missing") {
		t.Fatalf("fixture absent root problems = %v", problems)
	}
}

func TestLegacyMissingMetadataIsReportedFirst(t *testing.T) {
	fixture := legacyPopulatedFixture(t)
	if err := os.Remove(filepath.Join(fixture.directory, "complete.json")); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(fixture.directory, "checksums.txt")); err != nil {
		t.Fatal(err)
	}

	problems := fixture.inv.Verify(fixture.root)

	want := []string{
		"missing cache metadata: checksums.txt",
		"missing cache metadata: complete.json",
	}
	if !slices.Equal(problems, want) {
		t.Fatalf("problems = %v, want %v", problems, want)
	}
}

func TestLegacyGenerationProblems(t *testing.T) {
	t.Run("missing artifact", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		if err := os.Remove(filepath.Join(fixture.directory, "nested", "b.bin")); err != nil {
			t.Fatal(err)
		}

		want := []string{"missing artifact: b (nested/b.bin)"}
		if problems := fixture.inv.Verify(fixture.root); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("corrupted artifact", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		legacyWriteFile(t, fixture.directory, "manifests/a.yaml", []byte("tampered"))

		want := []string{"checksum mismatch: a (manifests/a.yaml)"}
		if problems := fixture.inv.Verify(fixture.root); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("mismatched checksums listing", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		legacyWriteFile(t, fixture.directory, "checksums.txt", []byte("deadbeef  a\n"))

		if problems := fixture.inv.Verify(fixture.root); !containsProblem(
			problems,
			"checksums.txt does not match the active lock inventory",
		) {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("mismatched artifacts inventory", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		entries := artifactEntries(fixture.inv.Artifacts)
		entries[0].SHA256 = sha256Hex([]byte("different"))

		data, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}

		legacyWriteFile(t, fixture.directory, "artifacts.json", append(data, '\n'))

		if problems := fixture.inv.Verify(fixture.root); !containsProblem(
			problems,
			"artifacts.json does not match the active lock inventory",
		) {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("mismatched oci inventory", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		legacyWriteFile(t, fixture.directory, "oci-images.json", []byte("[{}]\n"))

		if problems := fixture.inv.Verify(fixture.root); !containsProblem(
			problems,
			"oci-images.json does not match the active lock inventory",
		) {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("malformed metadata", func(t *testing.T) {
		fixture := legacyPopulatedFixture(t)
		legacyWriteFile(t, fixture.directory, "oci-images.json", []byte("not json"))

		if problems := fixture.inv.Verify(fixture.root); !containsProblem(
			problems,
			"invalid oci-images.json",
		) {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("mismatched completion marker", func(t *testing.T) {
		contents := []string{
			fmt.Sprintf(
				`{"schema_version":1,"lock_sha256":%q,"artifact_count":2,"oci_image_count":1}`+"\n",
				strings.Repeat("1", 64),
			),
			`{"schema_version":1,"lock_sha256":"BAD","artifact_count":2,"oci_image_count":1}` + "\n",
			`{"schema_version":1,"lock_sha256":"0","artifact_count":9,"oci_image_count":1}` + "\n",
		}
		for _, content := range contents {
			fixture := legacyPopulatedFixture(t)
			legacyWriteFile(t, fixture.directory, "complete.json", []byte(content))

			problems := fixture.inv.Verify(fixture.root)
			if !containsProblem(problems, "complete.json does not describe the active lock") {
				t.Fatalf("content %q reported %v", content, problems)
			}
		}
	})
}

func TestLegacyOCILayoutValidation(t *testing.T) {
	t.Run("valid layout", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}
		if problems := legacyLayoutProblems(t, root, image); len(problems) != 0 {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("bad layout marker", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)
		legacyWriteFile(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"2.0.0"}`))

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"invalid OCI layout marker for kind-node"}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("index with two manifests", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)
		index := fmt.Sprintf(`{"manifests":[{"digest":%q},{"digest":%q}]}`, digest, digest)
		legacyWriteFile(t, layout, "index.json", []byte(index))

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"OCI index for kind-node must contain exactly one manifest"}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("manifest digest mismatch", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)
		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@sha256:" + strings.Repeat("a", 64), Platform: legacyPlatform,
		}

		problems := legacyLayoutProblems(t, root, image)
		if !containsProblem(problems, "OCI manifest digest mismatch for kind-node") {
			t.Fatalf("problems = %v", problems)
		}

		if containsProblem(problems, "missing OCI blob") {
			t.Fatalf("index still points at %s but reported missing blob: %v", digest, problems)
		}
	})
	t.Run("missing manifest blob", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)

		hash := strings.TrimPrefix(digest, "sha256:")
		if err := os.Remove(filepath.Join(layout, "blobs", "sha256", hash)); err != nil {
			t.Fatal(err)
		}

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"missing OCI blob for manifest kind-node: " + digest}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("corrupted blob", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyPlatform)
		hash := strings.TrimPrefix(digest, "sha256:")
		legacyWriteFile(t, layout, "blobs/sha256/"+hash, []byte("tampered"))

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"checksum mismatch for OCI blob manifest kind-node: " + digest}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("platform mismatch", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		digest := legacyBuildLayout(t, layout, legacyLinuxOS+"/arm64")
		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"OCI platform mismatch for kind-node: got linux/arm64, want linux/amd64"}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("layout without config", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		manifest := []byte(`{"schemaVersion":2,"layers":[]}`)
		digest := legacyWriteBlob(t, layout, manifest)
		index := fmt.Sprintf(`{"manifests":[{"digest":%q}]}`, digest)
		legacyWriteFile(t, layout, "index.json", []byte(index))
		legacyWriteFile(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@" + digest, Platform: legacyPlatform,
		}

		want := []string{"OCI manifest for kind-node has no config descriptor"}
		if problems := legacyLayoutProblems(t, root, image); !slices.Equal(problems, want) {
			t.Fatalf("problems = %v, want %v", problems, want)
		}
	})
	t.Run("missing index", func(t *testing.T) {
		root := t.TempDir()
		layout := filepath.Join(root, legacyLayoutPath)
		legacyWriteFile(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))

		image := Image{
			ID: legacyKindNodeID, CachePath: legacyLayoutPath,
			Reference: legacyKindestRepo + "@sha256:" + strings.Repeat("0", 64), Platform: legacyPlatform,
		}

		problems := legacyLayoutProblems(t, root, image)
		if len(problems) != 1 || !strings.HasPrefix(problems[0], "invalid OCI index for kind-node") {
			t.Fatalf("problems = %v", problems)
		}
	})
	t.Run("invalid blob digest", func(t *testing.T) {
		opened, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		_, problems, ok := validateOCIBlob(opened, "base", "md5:abc", "manifest x", nil)
		if closeErr := opened.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}

		want := []string{`invalid OCI digest for manifest x: "md5:abc"`}
		if ok || !slices.Equal(problems, want) {
			t.Fatalf("ok=%v problems=%v, want %v", ok, problems, want)
		}
	})
}
