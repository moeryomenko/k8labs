package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestGoldenComparisonRejectsMismatch(t *testing.T) {
	dir := t.TempDir()
	expected := golden{Argv: []string{"--config", "<WORK>/config"}, Status: 1, Stdout: "hello <WORK>", Stderr: "failure"}

	b, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}

	fixture := filepath.Join(dir, "expected")
	if err = os.WriteFile(fixture, []byte(strings.Repeat(string(b)+"\n", fixtureCaseCount)), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "go.norm.out"), []byte("hello "+dir), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "go.norm.err"), []byte("failure"), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{fixture, "1", dir, "1", "--config", filepath.Join(dir, "config")}
	if err = check(args); err != nil {
		t.Fatal(err)
	}

	args[3] = "0"
	if err = check(args); err == nil {
		t.Fatal("wrong exit code accepted")
	}

	args[3] = "1"

	args[5] = "different"
	if err = check(args); err == nil {
		t.Fatal("wrong args accepted")
	}
}

func TestFixtureGeneratorsCreateExpectedTrees(t *testing.T) {
	t.Chdir(filepath.Join("..", ".."))

	work := t.TempDir()
	if err := cacheFixture([]string{work}); err != nil {
		t.Fatal(err)
	}

	lockBytes, err := os.ReadFile(filepath.Join(work, "cache", "lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	if err = lockfile.Validate(lockBytes); err != nil {
		t.Fatalf("generated lock rejected: %v", err)
	}

	digest, err := lockfile.Digest(lockBytes)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(filepath.Join(work, "cache", "roots", "valid", "locks", digest, "complete.json")); err != nil {
		t.Fatalf("valid cache generation missing: %v", err)
	}

	data, err := buildCacheFixtureData()
	if err != nil {
		t.Fatal(err)
	}

	corruptLayer, err := os.ReadFile(filepath.Join(
		work, "cache", "roots", "layer-corrupt", "locks", digest, "oci", "kind-node", "blobs", keySHA256, data.layerHex,
	))
	if err != nil {
		t.Fatal(err)
	}

	if string(corruptLayer) != "tampered" {
		t.Fatalf("corrupt layer fixture = %q", corruptLayer)
	}

	if _, err = os.Stat(filepath.Join(
		work, "cache", "roots", "layer-missing", "locks", digest, "oci", "kind-node", "blobs", keySHA256, data.layerHex,
	)); !os.IsNotExist(err) {
		t.Fatalf("missing layer fixture still present: %v", err)
	}

	if err = snapshotFixture([]string{work}); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(filepath.Join(
		work,
		"snapshots",
		"valid",
		"store",
		"k8labs",
		"snapshots",
		"2100-01-01T00-00-00Z",
		"metadata.json",
	)); err != nil {
		t.Fatalf("snapshot fixture missing: %v", err)
	}

	if _, err = os.Stat(filepath.Join(
		work, "snapshots", "overlay-pin", "store", "k8labs", "overlay", "disk.qcow2",
	)); err != nil {
		t.Fatalf("snapshot overlay fixture missing: %v", err)
	}

	emptySnapshot := filepath.Join(
		work, "snapshots", "empty-dir", "store", "k8labs", "snapshots", "2100-01-02T00-00-00Z",
	)
	if _, err = os.Stat(emptySnapshot); err != nil {
		t.Fatalf("empty snapshot directory missing: %v", err)
	}

	if _, err = os.Stat(filepath.Join(emptySnapshot, "metadata.json")); !os.IsNotExist(err) {
		t.Fatalf("empty snapshot unexpectedly has metadata: %v", err)
	}

	if err = imageFixture([]string{work}); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(filepath.Join(work, "images", "present-imgs", "base.qcow2")); err != nil {
		t.Fatalf("image fixture missing: %v", err)
	}

	if err = validationFixture([]string{
		filepath.Join("internal", "validation", "testdata", "validation"),
		filepath.Join(work, "validation-fixtures"),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(filepath.Join(work, "validation-fixtures", "bad-network.yaml")); err != nil {
		t.Fatalf("validation fixture missing: %v", err)
	}
}

func TestNegativeFixturesIncludeLockCases(t *testing.T) {
	t.Chdir(filepath.Join("..", ".."))

	work := t.TempDir()
	lab := filepath.Join(work, "lab")

	if err := os.MkdirAll(filepath.Join(lab, "capi"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"k8labs.yaml", "capi/cluster.yaml", "tests/cli-fixtures/versions.lock.yaml"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		target := path
		if path == "tests/cli-fixtures/versions.lock.yaml" {
			target = "versions.lock.yaml"
		}

		if err := os.WriteFile(filepath.Join(lab, target), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Chdir(lab)

	dest := filepath.Join(work, "negative")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := negative([]string{dest}); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"default-missing.yaml",
		"manifest-missing.yaml",
		"lock-schema-v1.yaml",
		"lock-schema-v1-config.yaml",
	} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatalf("negative fixture %s missing: %v", name, err)
		}
	}
}

func TestImageCheckRejectsWrongJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "image.json")
	if err := os.WriteFile(p, []byte(`{"directory":"/lab/build","images":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := image([]string{"list", p, "/lab"}); err != nil {
		t.Fatal(err)
	}

	if err := image([]string{"status", p, "/lab"}); err == nil {
		t.Fatal("wrong schema accepted")
	}
}
