package operational

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestOperationalCommandsOffline(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()

	bin := filepath.Join(dir, "bin")
	if err = os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	build := exec.Command(
		"go",
		"build",
		"-o",
		bin,
		"./cmd/lock",
		"./cmd/cache",
		"./cmd/offline",
		"./cmd/normalize-manifest",
		"./cmd/run-bundle",
	)
	build.Dir = root

	build.Env = append(os.Environ(), "GOMAXPROCS=2")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}

	call := func(name string, offline bool, args ...string) (string, error) {
		t.Helper()

		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Dir = root

		cmd.Env = append(os.Environ(), "OFFLINE="+map[bool]string{true: "1", false: "0"}[offline])
		out, e := cmd.CombinedOutput()

		return string(out), e
	}

	out, err := call("lock", true)
	if err != nil ||
		strings.TrimSpace(out) != "lock_sha256=2b11278e2562974d811b72ab8a3ea29498e6c790ce4a7493c5969d66850acecd" {
		t.Fatalf("lock: %q %v", out, err)
	}

	out, err = call("offline", true, "--cache-root", filepath.Join(dir, "missing"), "--network-operation")
	if err == nil || !strings.Contains(out, "forbids network access") {
		t.Fatalf("offline: %q %v", out, err)
	}

	out, err = call("cache", true, "--cache-root", filepath.Join(dir, "missing"), "--populate")
	if err == nil || !strings.Contains(out, "OFFLINE=1") {
		t.Fatalf("cache offline: %q %v", out, err)
	}
	// Build a small, self-contained lock/cache fixture while retaining the real
	// upgrade matrix. Only fake local bytes are written; no network is used.
	rawLock, err := os.ReadFile(filepath.Join(root, "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	canonical, err := lockfile.Canonical(rawLock)
	if err != nil {
		t.Fatal(err)
	}

	var fixture map[string]any
	if err = json.Unmarshal(canonical, &fixture); err != nil {
		t.Fatal(err)
	}

	payload := []byte("offline artifact")
	sum := sha256.Sum256(payload)
	fixture["artifacts"] = []any{
		map[string]any{
			"id":         "offline-fixture",
			"cache_path": "fixtures/payload",
			"sha256":     fmt.Sprintf("%x", sum),
			"url":        "https://example.test/fixture",
		},
	}
	fixture["oci_images"] = []any{}

	fixtureBytes, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}

	fixturePath := filepath.Join(dir, "lock.json")
	if err = os.WriteFile(fixturePath, fixtureBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	digest, err := lockfile.Digest(fixtureBytes)
	if err != nil {
		t.Fatal(err)
	}

	cacheRoot := filepath.Join(dir, "cache")

	payloadPath := filepath.Join(cacheRoot, "locks", digest, "fixtures", "payload")
	if err = os.MkdirAll(filepath.Dir(payloadPath), 0o700); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(payloadPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	out, err = call("cache", true, "--lock", fixturePath, "--cache-root", cacheRoot, "--write-metadata")
	if err != nil {
		t.Fatalf("cache metadata: %s %v", out, err)
	}

	out, err = call("offline", true, "--lock", fixturePath, "--cache-root", cacheRoot, "--lock-digest", digest)
	if err != nil || strings.TrimSpace(out) != filepath.Join(cacheRoot, "locks", digest) {
		t.Fatalf("offline complete cache: %s %v", out, err)
	}

	out, err = call("offline", true, "--lock", fixturePath, "--cache-root", cacheRoot, "--lock-digest", "")
	if err == nil || !strings.Contains(out, "does not match") {
		t.Fatalf("offline mismatch: %s %v", out, err)
	}

	out, err = call("cache", true, "--cache-root", filepath.Join(dir, "missing"), "--check-upgrade-artifacts")
	if err == nil || !strings.Contains(out, "ERROR:") {
		t.Fatalf("cache missing: %q %v", out, err)
	}

	source := filepath.Join(dir, "in.yaml")
	destination := filepath.Join(dir, "nested", "out.yaml")

	if err = os.WriteFile(source, []byte("tag: ${VERSION:=v1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err = call("normalize-manifest", true, source, destination)
	if err != nil {
		t.Fatalf("normalize: %s %v", out, err)
	}

	normalized, err := os.ReadFile(destination)
	if err != nil || string(normalized) != "tag: v1\n" {
		t.Fatalf("normalized %q %v", normalized, err)
	}

	info, err := os.Stat(destination)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("normalized output is not private: %v %v", info, err)
	}

	out, err = call("run-bundle", true, "--root", filepath.Join(dir, "runs"), "--run-id", "example")
	if err != nil {
		t.Fatalf("bundle: %s %v", out, err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "runs", "example", "run.json"))
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]any
	if err = json.Unmarshal(data, &doc); err != nil || doc["status"] != "complete" || doc["offline"] != true {
		t.Fatalf("bundle %s %v", data, err)
	}
}
