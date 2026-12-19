package addons

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestRealCorpusFidelityAndReadOnlyCheck(t *testing.T) {
	root := "../.."

	files, err := Generate(root, DefaultLimit, "k8labs")
	if err != nil {
		t.Fatal(err)
	}

	for _, addon := range []string{"rbac", "coredns", ciliumLabel} {
		inputs, err := discover(root, addon, addon == ciliumLabel)
		if err != nil {
			t.Fatal(err)
		}

		remaining := map[string][]byte{}
		for _, e := range inputs {
			remaining[e.key] = e.data
		}

		for name, raw := range files {
			if !strings.HasPrefix(name, addon+"-manifests") {
				continue
			}

			var doc secret
			if err = yaml.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}

			sum := 0
			for key, value := range doc.Data {
				sum += len(value)

				payload, err := base64.StdEncoding.DecodeString(value)
				if err != nil || !bytes.Equal(payload, remaining[key]) {
					t.Fatalf("payload mismatch %s/%s", name, key)
				}

				delete(remaining, key)
			}

			if addon == ciliumLabel && sum > DefaultLimit {
				t.Fatalf("oversized %s", name)
			}
		}

		if len(remaining) > 0 {
			t.Fatalf("missing %s payloads: %d", addon, len(remaining))
		}
	}

	dir := t.TempDir()
	if err = Write(dir, files); err != nil {
		t.Fatal(err)
	}

	if err = Check(dir, files); err != nil {
		t.Fatal(err)
	}

	for name, original := range files {
		path := filepath.Join(dir, name)
		if err = os.WriteFile(path, append(append([]byte(nil), original...), []byte("---\nkind: Secret\n")...), 0o600); err != nil {
			t.Fatal(err)
		}

		if err = Check(dir, files); err == nil {
			t.Fatal("accepted extra YAML document")
		}

		if err = os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}

		break
	}

	for name := range files {
		if err = os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}

		break
	}

	if err = Check(dir, files); err == nil {
		t.Fatal("accepted missing generated file")
	}
}

func TestRejectsDuplicatesOversizedAndSymlink(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"rbac", "coredns", ciliumLabel} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(root, name, "a.yaml"), []byte("kind: X\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := Generate(root, 1, "cluster"); err == nil {
		t.Fatal("accepted oversized payload")
	}

	if err := os.Mkdir(filepath.Join(root, ciliumLabel, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"nested--dup.yaml", "nested/dup.yaml"} {
		if err := os.WriteFile(filepath.Join(root, ciliumLabel, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := Generate(root, DefaultLimit, "cluster"); err == nil {
		t.Fatal("accepted key collision")
	}

	target := filepath.Join(root, "coredns", "linked.yaml")
	if err := os.Symlink(filepath.Join(root, "coredns", "a.yaml"), target); err != nil {
		t.Fatal(err)
	}

	if _, err := Generate(root, DefaultLimit, "cluster"); err == nil {
		t.Fatal("accepted linked input")
	}
}
