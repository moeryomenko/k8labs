package sysextdownloader

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func project(t *testing.T, id, name string, payload []byte) (projectRoot, resolverPath, temporaryPath string) {
	t.Helper()

	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()

	root := filepath.Join(tmp, "project")
	for _, d := range []string{"extensions", "sysext", "bin"} {
		if err = os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	copyFile := func(src, dst string) {
		b, e := os.ReadFile(src)
		if e != nil {
			t.Fatal(e)
		}

		if e = os.WriteFile(dst, b, 0o700); e != nil {
			t.Fatal(e)
		}
	}
	copyFile(
		filepath.Join(repo, "extensions", "download-sysexts.sh"),
		filepath.Join(root, "extensions", "download-sysexts.sh"),
	)

	lockBytes, err := os.ReadFile(filepath.Join(repo, "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Artifacts []struct {
			ID  string `yaml:"id"`
			URL string `yaml:"url"`
			SHA string `yaml:"sha256"`
		} `yaml:"artifacts"`
		Upgrade []struct {
			ID  string `yaml:"id"`
			URL string `yaml:"url"`
			SHA string `yaml:"sha256"`
		} `yaml:"guest_upgrade_artifacts"`
	}
	if err = yaml.Unmarshal(lockBytes, &doc); err != nil {
		t.Fatal(err)
	}

	oldURL, oldSHA := "", ""

	for _, a := range append(doc.Artifacts, doc.Upgrade...) {
		if a.ID == id {
			oldURL, oldSHA = a.URL, a.SHA
		}
	}

	if oldURL == "" {
		t.Fatal("artifact missing")
	}

	newURL := "https://fixture.invalid/" + name
	sum := sha256.Sum256(payload)
	s := strings.Replace(string(lockBytes), oldURL, newURL, 1)

	s = strings.Replace(s, oldSHA, fmt.Sprintf("%x", sum), 1)
	if err = os.WriteFile(filepath.Join(root, "versions.lock.yaml"), []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}

	manifest, err := os.ReadFile(filepath.Join(repo, "extensions", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	m := strings.Replace(string(manifest), oldURL, newURL, 1)
	if err = os.WriteFile(filepath.Join(root, "extensions", "manifest.yaml"), []byte(m), 0o600); err != nil {
		t.Fatal(err)
	}

	resolver := filepath.Join(tmp, "resolver")
	build := exec.Command("go", "build", "-o", resolver, "./cmd/artifact-values")

	build.Dir = repo
	if output, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build: %s %v", output, e)
	}

	script := `#!/bin/sh
set -eu
[ "$1" = -C ]; shift 2
[ "$1" = run ]; shift 2
exec "$RESOLVER" "$@"
`
	if err = os.WriteFile(filepath.Join(root, "bin", "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	curl := `#!/bin/sh
set -eu
out= url=
while [ "$#" -gt 0 ]; do case "$1" in -o) out=$2; shift 2;; -*) shift;; *) url=$1; shift;; esac; done
printf '%s\n' "$url" >> "$CURL_LOG"
cp -- "$FAKE_RESPONSE" "$out"
`
	if err = os.WriteFile(filepath.Join(root, "bin", "curl"), []byte(curl), 0o700); err != nil {
		t.Fatal(err)
	}

	return root, resolver, tmp
}

func run(t *testing.T, root, resolver, tmp, name string, payload []byte, offline bool) (string, error) {
	t.Helper()

	response := filepath.Join(tmp, "response")
	if err := os.WriteFile(response, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", filepath.Join(root, "extensions", "download-sysexts.sh"), "--sequential", name)
	cmd.Dir = root
	cmd.Env = append(
		os.Environ(),
		"PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
		"RESOLVER="+resolver,
		"FAKE_RESPONSE="+response,
		"CURL_LOG="+filepath.Join(tmp, "curl.log"),
		fmt.Sprintf("OFFLINE=%d", map[bool]int{false: 0, true: 1}[offline]),
	)
	out, err := cmd.CombinedOutput()

	return string(out), err
}

func TestTamperAndStaleCache(t *testing.T) {
	expected := []byte("pinned kubelet bytes")
	root, resolver, tmp := project(t, "kubelet-v1.37.0", "kubelet", expected)

	out, err := run(t, root, resolver, tmp, "kubelet", []byte("tampered"), false)
	if err == nil || !strings.Contains(out, "sha256 mismatch") {
		t.Fatalf("%s %v", out, err)
	}

	target := filepath.Join(root, "sysext", "kubelet", "usr", "bin", "kubelet")
	if _, err = os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("tampered file published")
	}

	if out, err = run(t, root, resolver, tmp, "kubelet", expected, false); err != nil {
		t.Fatalf("%s %v", out, err)
	}

	if out, err = run(t, root, resolver, tmp, "kubelet", expected, true); err != nil ||
		!strings.Contains(out, "already available") {
		t.Fatalf("offline cache hit: %s %v", out, err)
	}

	if err = os.WriteFile(target, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err = run(t, root, resolver, tmp, "kubelet", expected, false); err != nil {
		t.Fatalf("%s %v", out, err)
	}

	b, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(b, expected) {
		t.Fatal("stale file not replaced")
	}

	log, err := os.ReadFile(filepath.Join(tmp, "curl.log"))
	if err != nil || len(strings.Split(strings.TrimSpace(string(log)), "\n")) != 3 {
		t.Fatalf("curl log %q %v", log, err)
	}
}

func TestStaleCRIOExtractionIsNotReused(t *testing.T) {
	data := []byte("pinned crio archive")
	root, resolver, tmp := project(t, "cri-o-v1.37.0", "cri-o", data)

	stale := filepath.Join(root, "sysext", "cri-o", ".download.tmp", "stale", "bin")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stale, "crictl"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := `#!/bin/sh
set -eu
extract=
while [ "$#" -gt 0 ]; do case "$1" in -C) extract=$2; shift 2;; *) shift;; esac; done
mkdir -p "$extract/release/bin"
printf 'new crio' > "$extract/release/bin/crio"
printf 'new pinns' > "$extract/release/bin/pinns"
`
	if err := os.WriteFile(filepath.Join(root, "bin", "tar"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}

	out, err := run(t, root, resolver, tmp, "cri-o", data, false)
	if err == nil || !strings.Contains(out, "crictl") {
		t.Fatalf("%s %v", out, err)
	}

	if _, err = os.Stat(filepath.Join(root, "build", ".sysext-download-cache", "cri-o.version")); !os.IsNotExist(err) {
		t.Fatal("stale marker published")
	}
}

func TestOfflineCacheMissDoesNotInvokeCurl(t *testing.T) {
	expected := []byte("offline fixture")
	root, resolver, tmp := project(t, "kubelet-v1.37.0", "kubelet", expected)

	out, err := run(t, root, resolver, tmp, "kubelet", expected, true)
	if err == nil || !strings.Contains(out, "offline cache miss") {
		t.Fatalf("%s %v", out, err)
	}

	if _, err = os.Stat(filepath.Join(tmp, "curl.log")); !os.IsNotExist(err) {
		t.Fatal("offline miss invoked curl")
	}
}

func TestOfflineDryRunDoesNotCallCurlOrCreateLock(t *testing.T) {
	expected := []byte("offline fixture")
	root, resolver, tmp := project(t, "kubelet-v1.37.0", "kubelet", expected)
	cmd := exec.Command("sh", filepath.Join(root, "extensions", "download-sysexts.sh"), "--dry-run", "kubelet")
	cmd.Dir = root
	cmd.Env = append(
		os.Environ(),
		"OFFLINE=1",
		"PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
		"RESOLVER="+resolver,
		"CURL_LOG="+filepath.Join(tmp, "curl.log"),
	)

	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "[DRY-RUN]") {
		t.Fatalf("%s %v", out, err)
	}

	for _, p := range []string{filepath.Join(tmp, "curl.log"), filepath.Join(root, "sysext", "kubelet.lock"), filepath.Join(root, "sysext", "kubelet", "usr", "bin", "kubelet")} {
		if _, err = os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("preview changed %s: %v", p, err)
		}
	}
}
