package cache

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadInventoryRejectsUnsafeAndReservedPaths(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, path := range []string{".", "lock.json", "artifacts.json", "oci-images.json", "checksums.txt", "complete.json"} {
		raw := []byte(
			fmt.Sprintf(
				"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: %q\n    sha256: %s\n    url: https://example.invalid/a\n",
				path,
				digest,
			),
		)
		if _, err := ReadInventory(raw); err == nil {
			t.Fatalf("unsafe cache path %q accepted", path)
		}
	}

	root, _, _ := offlineFixture(t)

	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: lock.json\n    sha256: %s\n    url: https://example.invalid/a\n",
			digest,
		),
	)
	if _, err := PopulateContext(context.Background(), root, "", raw); err == nil {
		t.Fatal("reserved cache path populated")
	}

	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("rejected inventory changed root: %v", err)
	}
}

func TestVerifyReportsMetadataFailuresWithoutRepair(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{"missing lock", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.Remove(filepath.Join(dir, "lock.json")); err != nil {
				t.Fatal(err)
			}
		}, "lock.json"},
		{"lock identity", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "lock.json"), []byte("{\"schema_version\":2}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "lock digest mismatch"},
		{"corrupt artifacts", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "artifacts.json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "invalid artifacts.json"},
		{"corrupt complete", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "complete.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "invalid complete.json"},
		{"missing complete", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.Remove(filepath.Join(dir, "complete.json")); err != nil {
				t.Fatal(err)
			}
		}, "complete.json"},
		{"oversized metadata", func(t *testing.T, dir string) {
			t.Helper()

			path := filepath.Join(dir, "complete.json")
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := os.Truncate(path, (64<<20)+1); err != nil {
				t.Fatal(err)
			}
		}, "exceeds metadata size limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, mirror, lock := offlineFixture(t)

			dest, err := PopulateContext(context.Background(), root, mirror, lock)
			if err != nil {
				t.Fatal(err)
			}

			inv, err := ReadInventory(lock)
			if err != nil {
				t.Fatal(err)
			}

			tc.mutate(t, dest)
			before := cacheTreeState(t, dest)
			problems := inv.Verify(root)

			after := cacheTreeState(t, dest)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("verification mutated the inspected generation")
			}

			if len(problems) == 0 || !containsProblem(problems, tc.want) {
				t.Fatalf("problems %v do not mention %q", problems, tc.want)
			}
		})
	}
}

func TestVerifyReportsLegacyProblemTexts(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, string)
		want   []string
	}{
		{"missing artifact", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.Remove(filepath.Join(dir, "files", "a")); err != nil {
				t.Fatal(err)
			}
		}, []string{"missing artifact: a (files/a)"}},
		{"corrupt artifact", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "files", "a"), []byte("tampered"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"checksum mismatch: a (files/a)"}},
		{"missing metadata", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.Remove(filepath.Join(dir, "artifacts.json")); err != nil {
				t.Fatal(err)
			}
		}, []string{"missing cache metadata: artifacts.json"}},
		{"artifacts inventory mismatch", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "artifacts.json"), []byte("[]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"artifacts.json does not match the active lock inventory"}},
		{"images inventory mismatch", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "oci-images.json"), []byte("[{}]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"oci-images.json does not match the active lock inventory"}},
		{"checksums mismatch", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte("bad\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"checksums.txt does not match the active lock inventory"}},
		{"completion mismatch", func(t *testing.T, dir string) {
			t.Helper()

			body := "{\"schema_version\":1,\"lock_sha256\":\"bad\",\"artifact_count\":1,\"oci_image_count\":0}\n"
			if err := os.WriteFile(filepath.Join(dir, "complete.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"complete.json does not describe the active lock"}},
		{"lock schema missing", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "lock.json"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"lock.json does not match the active lock"}},
		{"lock digest mismatch", func(t *testing.T, dir string) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(dir, "lock.json"), []byte("{\"schema_version\":2}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"lock.json does not match the active lock: lock digest mismatch"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, mirror, lock := offlineFixture(t)

			dest, err := PopulateContext(context.Background(), root, mirror, lock)
			if err != nil {
				t.Fatal(err)
			}

			inv, err := ReadInventory(lock)
			if err != nil {
				t.Fatal(err)
			}

			tc.mutate(t, dest)

			problems := inv.Verify(root)
			if !reflect.DeepEqual(problems, tc.want) {
				t.Fatalf("problems %v, want %v", problems, tc.want)
			}
		})
	}
}

func cacheTreeState(t *testing.T, root string) map[string]string {
	t.Helper()

	state := map[string]string{}

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		state[rel] = fmt.Sprintf("%s:%d:%d", info.Mode(), info.Size(), info.ModTime().UnixNano())

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return state
}

func containsProblem(problems []string, want string) bool {
	for _, problem := range problems {
		if strings.Contains(problem, want) {
			return true
		}
	}

	return false
}

func coldFailureFixture(t *testing.T) (root, mirror string, lock []byte) {
	t.Helper()
	parent := t.TempDir()
	root = filepath.Join(parent, "cache")
	mirror = filepath.Join(parent, "mirror")
	layout := filepath.Join(mirror, "oci", "image")
	write := func(rel string, data []byte) {
		t.Helper()

		path := filepath.Join(layout, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := []byte(`{"os":"linux","architecture":"amd64"}`)
	cfgHash := sha256.Sum256(cfg)
	layer := []byte("layer")
	layerHash := sha256.Sum256(layer)
	manifest := []byte(
		fmt.Sprintf(`{"config":{"digest":"sha256:%x"},"layers":[{"digest":"sha256:%x"}]}`, cfgHash, layerHash),
	)
	manifestHash := sha256.Sum256(manifest)
	extra := []byte("extra")
	extraHash := sha256.Sum256(extra)

	write("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	write("index.json", []byte(fmt.Sprintf(`{"manifests":[{"digest":"sha256:%x"}]}`, manifestHash)))
	write(fmt.Sprintf("blobs/sha256/%x", manifestHash), manifest)
	write(fmt.Sprintf("blobs/sha256/%x", cfgHash), cfg)
	write(fmt.Sprintf("blobs/sha256/%x", layerHash), layer)
	write("extra", extra)

	lock = []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: extra\n    cache_path: oci/image/extra\n    sha256: %x\n    url: https://example.invalid/extra\noci_images:\n  - id: image\n    cache_path: oci/image\n    reference: example/image:tag@sha256:%x\n    platform: linux/amd64\n",
			extraHash,
			manifestHash,
		),
	)

	return root, mirror, lock
}

func TestPopulateFailureLeavesNoPartialRoot(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		name := "absent root"
		if preexisting {
			name = "existing empty root"
		}

		t.Run(name, func(t *testing.T) {
			root, mirror, lock := coldFailureFixture(t)
			if preexisting {
				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := PopulateContext(context.Background(), root, mirror, lock); err == nil {
				t.Fatal("conflicting mirror inputs populated")
			}

			if preexisting {
				entries, err := os.ReadDir(root)
				if err != nil || len(entries) != 0 {
					t.Fatalf("failed population left entries: %v %v", entries, err)
				}

				return
			}

			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("failed population left root: %v", err)
			}
		})
	}
}

func pruneLock(t *testing.T, tag string) []byte {
	t.Helper()

	data := []byte("artifact")
	sum := sha256.Sum256(data)

	return []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: %s\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
			tag,
			sum,
		),
	)
}

func TestPruneRefusesUnknownIncompleteAndCorruptGenerations(t *testing.T) {
	t.Run("unknown entry", func(t *testing.T) {
		root, mirror, lock := offlineFixture(t)

		active, err := PopulateContext(context.Background(), root, mirror, lock)
		if err != nil {
			t.Fatal(err)
		}

		unknown := filepath.Join(root, "locks", "not-a-digest")
		if err = os.MkdirAll(unknown, 0o700); err != nil {
			t.Fatal(err)
		}

		if _, err = PruneContext(context.Background(), root, filepath.Base(active), false); err == nil {
			t.Fatal("unknown generation accepted")
		}

		for _, path := range []string{active, unknown} {
			if _, statErr := os.Stat(path); statErr != nil {
				t.Fatalf("entry removed after refusal: %v", statErr)
			}
		}
	})
	t.Run("incomplete generation", func(t *testing.T) {
		root, mirror, lock := offlineFixture(t)

		active, err := PopulateContext(context.Background(), root, mirror, lock)
		if err != nil {
			t.Fatal(err)
		}

		incomplete := filepath.Join(root, "locks", strings.Repeat("b", 64))
		if err = os.MkdirAll(incomplete, 0o700); err != nil {
			t.Fatal(err)
		}

		if _, err = PruneContext(context.Background(), root, filepath.Base(active), false); err == nil {
			t.Fatal("incomplete generation accepted")
		}

		for _, path := range []string{active, incomplete} {
			if _, statErr := os.Stat(path); statErr != nil {
				t.Fatalf("entry removed after refusal: %v", statErr)
			}
		}
	})
	t.Run("corrupt generation blocks all removals", func(t *testing.T) {
		parent := t.TempDir()

		root, mirror := filepath.Join(parent, "cache"), filepath.Join(parent, "mirror")
		if err := os.MkdirAll(filepath.Join(mirror, "files"), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(mirror, "files", "a"), []byte("artifact"), 0o600); err != nil {
			t.Fatal(err)
		}

		oldest, err := PopulateContext(context.Background(), root, mirror, pruneLock(t, "oldest"))
		if err != nil {
			t.Fatal(err)
		}

		corrupt, err := PopulateContext(context.Background(), root, mirror, pruneLock(t, "corrupt"))
		if err != nil {
			t.Fatal(err)
		}

		active, err := PopulateContext(context.Background(), root, mirror, pruneLock(t, "active"))
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(corrupt, "files", "a"), []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err = PruneContext(context.Background(), root, filepath.Base(active), false); err == nil {
			t.Fatal("corrupt generation accepted")
		}

		for _, path := range []string{oldest, corrupt, active} {
			if _, statErr := os.Stat(path); statErr != nil {
				t.Fatalf("generation removed after refusal: %v", statErr)
			}
		}
	})
}

func TestPruneDryRunCreatesNoLeaseAndMissingRootIsNoOp(t *testing.T) {
	root, mirror, _ := offlineFixture(t)
	if err := os.MkdirAll(filepath.Join(mirror, "files"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(mirror, "files", "a"), []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}

	old, err := PopulateContext(context.Background(), root, mirror, pruneLock(t, "old"))
	if err != nil {
		t.Fatal(err)
	}

	active, err := PopulateContext(context.Background(), root, mirror, pruneLock(t, "active"))
	if err != nil {
		t.Fatal(err)
	}

	lease := filepath.Join(root, ".populate.lock")
	if err = os.Remove(lease); err != nil {
		t.Fatal(err)
	}

	found, err := PruneContext(context.Background(), root, filepath.Base(active), true)
	if err != nil || len(found) != 1 || found[0] != filepath.Base(old) {
		t.Fatalf("dry run found %v err %v", found, err)
	}

	if _, err = os.Lstat(lease); !os.IsNotExist(err) {
		t.Fatalf("dry run created lease: %v", err)
	}

	for _, path := range []string{old, active} {
		if _, err = os.Stat(path); err != nil {
			t.Fatalf("dry run removed generation: %v", err)
		}
	}

	if err = os.WriteFile(filepath.Join(old, "files", "a"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = PruneContext(context.Background(), root, filepath.Base(active), true); err == nil {
		t.Fatal("dry run accepted corrupt generation")
	}

	if _, err = os.Lstat(lease); !os.IsNotExist(err) {
		t.Fatalf("failed dry run created lease: %v", err)
	}

	missing := filepath.Join(t.TempDir(), "missing")
	for _, dry := range []bool{true, false} {
		if removed, err := PruneContext(context.Background(), missing, strings.Repeat("a", 64), dry); err != nil ||
			len(removed) != 0 {
			t.Fatalf("missing root prune dry=%v removed=%v err=%v", dry, removed, err)
		}

		if _, err := os.Lstat(missing); !os.IsNotExist(err) {
			t.Fatalf("prune created missing root: %v", err)
		}
	}
}
