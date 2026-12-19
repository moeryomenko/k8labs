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
	if err = os.WriteFile(fixture, []byte(strings.Repeat(string(b)+"\n", 105)), 0o600); err != nil {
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

	if err = imageFixture([]string{work}); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(filepath.Join(work, "images", "present-imgs", "base.qcow2")); err != nil {
		t.Fatalf("image fixture missing: %v", err)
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
