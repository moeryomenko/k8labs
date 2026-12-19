package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func imageFixture(t *testing.T) (inventory cache.Inventory, fixtureRoot, manifestDigest string) {
	t.Helper()

	cfg := []byte(`{"os":"linux","architecture":"amd64"}`)
	ch := sha256.Sum256(cfg)
	layer := []byte("layer")
	lh := sha256.Sum256(layer)
	manifest := []byte(fmt.Sprintf(`{"config":{"digest":"sha256:%x"},"layers":[{"digest":"sha256:%x"}]}`, ch, lh))
	mh := sha256.Sum256(manifest)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\noci_images:\n  - id: image\n    cache_path: oci/image\n    reference: example/image:tag@sha256:%x\n    platform: linux/amd64\n",
			mh,
		),
	)

	inv, err := cache.ReadInventory(raw)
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
				mh,
				mh,
			),
		),
	)
	write(
		"complete.json",
		[]byte(fmt.Sprintf(`{"schema_version":1,"lock_sha256":%q,"artifact_count":0,"oci_image_count":1}`, inv.Digest)),
	)
	write("oci/image/oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	write("oci/image/index.json", []byte(fmt.Sprintf(`{"manifests":[{"digest":"sha256:%x"}]}`, mh)))
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", mh), manifest)
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", ch), cfg)
	write(fmt.Sprintf("oci/image/blobs/sha256/%x", lh), layer)

	return inv, root, fmt.Sprintf("sha256:%x", mh)
}

type absentImageError struct{}

func (absentImageError) Error() string { return "image absent" }
func (absentImageError) ExitCode() int { return 1 }

func TestImportUsesVerifiedLayoutAndCleansTag(t *testing.T) {
	inv, root, digest := imageFixture(t)

	var calls []string

	run := func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "podman" && args[1] == commandImage {
			if args[2] == "exists" {
				return nil, absentImageError{}
			}

			if args[4] == "{{.Id}}" {
				return []byte("sha256:" + strings.Repeat("a", 64)), nil
			}

			return []byte(fmt.Sprintf(`["example/image@%s"]`, digest)), nil
		}

		if args[0] == "kind" {
			return nil, errors.New("load failed")
		}

		return nil, nil
	}

	err := importImages(context.Background(), inv, root, []string{commandImage}, "test", run)
	if err == nil || len(calls) != 8 || !strings.HasPrefix(calls[7], "podman untag ") {
		t.Fatalf("err=%v calls=%v", err, calls)
	}

	if !strings.Contains(calls[7], "podman untag example/image@"+digest+" example/image:sha256-") {
		t.Fatalf("untag must name source and owned tag: %s", calls[7])
	}

	if !strings.Contains(calls[0], "containers-storage:example/image@"+digest) {
		t.Fatalf("reference: %s", calls[0])
	}
}

func TestUnknownImageAndCorruptCacheStopBeforeRunner(t *testing.T) {
	inv, root, _ := imageFixture(t)
	calls := 0

	run := func(context.Context, ...string) ([]byte, error) { calls++; return nil, nil }
	if err := importImages(context.Background(), inv, root, []string{"missing"}, "", run); err == nil {
		t.Fatal("accepted unknown image")
	}

	if err := os.WriteFile(filepath.Join(inv.Directory(root), "oci", commandImage, "oci-layout"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := importImages(context.Background(), inv, root, nil, "", run); err == nil {
		t.Fatal("accepted corrupt cache")
	}

	if calls != 0 {
		t.Fatal("runner invoked before validation")
	}
}

func TestExistingAndReplacedStagingTagsArePreserved(t *testing.T) {
	for _, kind := range []string{existingLabel, "replaced"} {
		t.Run(kind, func(t *testing.T) {
			inv, root, digest := imageFixture(t)

			var calls []string

			run := func(_ context.Context, args ...string) ([]byte, error) {
				calls = append(calls, strings.Join(args, " "))
				if args[0] == "podman" && args[1] == commandImage {
					if args[2] == "exists" {
						if kind == existingLabel {
							return nil, nil
						}

						return nil, absentImageError{}
					}

					if args[4] == "{{.Id}}" {
						id := "a"
						if kind == "replaced" && strings.Contains(args[5], ":sha256-") {
							id = "b"
						}

						return []byte("sha256:" + strings.Repeat(id, 64)), nil
					}

					return []byte(fmt.Sprintf(`["example/image@%s"]`, digest)), nil
				}

				return nil, nil
			}
			if err := importImages(context.Background(), inv, root, nil, "test", run); err == nil {
				t.Fatal("accepted unsafe staging tag")
			}

			for _, call := range calls {
				if strings.HasPrefix(call, "podman untag ") || kind == existingLabel && strings.HasPrefix(call, "podman tag ") {
					t.Fatalf("unexpected tag mutation: %v", calls)
				}
			}
		})
	}
}

func TestNormalizeImageID(t *testing.T) {
	raw := strings.Repeat("a", 64)
	for _, input := range []string{raw, "sha256:" + raw} {
		got, err := normalizeImageID(input)
		if err != nil || got != "sha256:"+raw {
			t.Fatalf("%q: %q %v", input, got, err)
		}
	}

	if _, err := normalizeImageID(strings.Repeat("A", 64)); err == nil {
		t.Fatal("accepted invalid ID")
	}
}
