package operational

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

const (
	legacyCacheConfigFlag = "--config"
	legacyCacheCommand    = "cache"
	legacyCachePopulate   = "populate"
)

const legacyCacheEmptyLock = `schema_version: 2
platform: linux/amd64
fedora:
  release: "44"
  kernel: "7.3.0-65.fc46"
kubernetes:
  version: v1.37.0
  cri_o: v1.37.0
  crun: 1.29.1
  cni_plugins: v1.9.1
cilium:
  version: v1.20.2
  gateway_api: v1.6.2
cluster_api:
  version: v1.14.2
cert_manager:
  version: v1.21.2
  manifest:
    url: "https://github.com/cert-manager/cert-manager/releases/download/v1.21.2/cert-manager.yaml"
    sha256: "e03b668ec8675214af6b0a671699d088f2601fa3878e0dbe1b41d3feafd1879f"
cluster_api_hypervisor:
  version: v0.3.17
  commit: "9633fede2b0f6c5cec40a93f935e9ae823768a99"
  source:
    url: "https://codeload.github.com/moeryomenko/cluster-api-hypervisor/tar.gz/refs/tags/v0.3.17"
    sha256: "160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4"
  image:
    reference: "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10"
    platform: linux/amd64
oci_images: []
artifacts: []
guest_upgrade_artifacts:
  - id: kubelet-v1.37.0
    component: kubelet
    version: v1.37.0
    cache_path: guest/kubelet
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://example.invalid/kubelet"
  - id: control-plane-v1.37.0
    component: kubernetes-control-plane
    version: v1.37.0
    cache_path: guest/control-plane
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://example.invalid/control-plane"
  - id: cri-o-v1.37.0
    component: cri-o
    version: v1.37.0
    cache_path: guest/cri-o
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://example.invalid/cri-o"
kubernetes_upgrade_matrix:
  - kubernetes: v1.37.0
    kubelet_artifact: kubelet-v1.37.0
    control_plane_artifact: control-plane-v1.37.0
    cri_o: v1.37.0
    cri_o_artifact: cri-o-v1.37.0
kind:
  version: v0.33.0
  node_image: "kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
packer:
  version: v1.16.1
cloud_hypervisor:
  version: v53.0
`

type legacyCacheCLI struct {
	t         *testing.T
	binary    string
	dir       string
	home      string
	lab       string
	mirror    string
	cacheRoot string
	isolated  string
}

func TestLegacyCacheCLI(t *testing.T) {
	binary := buildLegacyCacheBinary(t)

	t.Run("populate with offline variable creates nothing", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath := fixture.writeLock("versions.lock.yaml", []byte(legacyCacheEmptyLock))
		cfg := fixture.writeConfig("config.yaml", lockPath, fixture.cacheRoot)

		for _, args := range [][]string{
			{legacyCacheConfigFlag, cfg, legacyCacheCommand, legacyCachePopulate},
			{
				legacyCacheConfigFlag, cfg, legacyCacheCommand, legacyCachePopulate,
				"--isolated-root", fixture.isolated, "--source-dir", fixture.mirror,
			},
		} {
			stdout, stderr, code := fixture.run([]string{"OFFLINE=1"}, args...)
			if code != 1 || stdout != "" ||
				!strings.Contains(stderr, "error: cache error: OFFLINE=1 forbids cache population from the network") ||
				strings.Contains(stderr, "panicked") {
				t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}

			legacyCacheAssertAbsent(t, fixture.cacheRoot)
			legacyCacheAssertAbsent(t, fixture.isolated)
		}
	})

	t.Run("populate with offline flag creates nothing", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath := fixture.writeLock("versions.lock.yaml", []byte(legacyCacheEmptyLock))
		cfg := fixture.writeConfig("config.yaml", lockPath, fixture.cacheRoot)

		for _, args := range [][]string{
			{"--offline", legacyCacheConfigFlag, cfg, legacyCacheCommand, legacyCachePopulate},
			{legacyCacheConfigFlag, cfg, legacyCacheCommand, legacyCachePopulate, "--offline"},
		} {
			stdout, stderr, code := fixture.run(nil, args...)
			if code != 1 || stdout != "" ||
				!strings.Contains(stderr, "error: cache error: OFFLINE=1 forbids cache population from the network") {
				t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}

			legacyCacheAssertAbsent(t, fixture.cacheRoot)
			legacyCacheAssertAbsent(t, fixture.isolated)
		}
	})

	t.Run("populate writes the python compatible layout", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lock := []byte(legacyCacheEmptyLock)
		lockPath := fixture.writeLock("versions.lock.yaml", lock)
		_ = fixture.populateLock(t, "config.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)

		entries, err := os.ReadDir(filepath.Join(fixture.isolated, "locks"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("generations = %v, %v", entries, err)
		}

		for _, name := range []string{
			"lock.json",
			"artifacts.json",
			"oci-images.json",
			"checksums.txt",
			"complete.json",
		} {
			info, err := os.Stat(filepath.Join(generation, name))
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("missing %s: %v", name, err)
			}
		}

		name := filepath.Base(generation)

		digest, err := lockfile.Digest(lock)
		if err != nil {
			t.Fatal(err)
		}

		if name != digest || len(name) != 64 || name != strings.ToLower(name) {
			t.Fatalf("generation name = %q, want canonical digest %q", name, digest)
		}

		if filepath.Dir(generation) != filepath.Join(fixture.isolated, "locks") {
			t.Fatalf("generation parent = %q", filepath.Dir(generation))
		}

		canonical, err := lockfile.Canonical(lock)
		if err != nil {
			t.Fatal(err)
		}

		lockJSON := legacyCacheReadFile(t, filepath.Join(generation, "lock.json"))
		if !bytes.Equal(lockJSON, canonical) || !bytes.HasSuffix(lockJSON, []byte("}\n")) ||
			bytes.Contains(lockJSON, []byte(": ")) {
			t.Fatalf("lock.json is not canonical JSON:\n%s", lockJSON)
		}

		if got := legacyCacheReadFile(t, filepath.Join(generation, "artifacts.json")); string(got) != "[]\n" {
			t.Fatalf("artifacts.json = %q", got)
		}

		if got := legacyCacheReadFile(t, filepath.Join(generation, "oci-images.json")); string(got) != "[]\n" {
			t.Fatalf("oci-images.json = %q", got)
		}

		if got := legacyCacheReadFile(t, filepath.Join(generation, "checksums.txt")); len(got) != 0 {
			t.Fatalf("checksums.txt = %q", got)
		}

		var marker struct {
			SchemaVersion int    `json:"schema_version"`
			LockSHA       string `json:"lock_sha256"`
			Artifacts     int    `json:"artifact_count"`
			Images        int    `json:"oci_image_count"`
		}

		complete := legacyCacheReadFile(t, filepath.Join(generation, "complete.json"))
		if err := json.Unmarshal(complete, &marker); err != nil {
			t.Fatal(err)
		}

		if marker.SchemaVersion != 1 || marker.LockSHA != name ||
			marker.Artifacts != 0 || marker.Images != 0 {
			t.Fatalf("complete.json = %+v", marker)
		}
	})

	t.Run("verify accepts a populated generation", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lock := []byte(legacyCacheEmptyLock)
		lockPath := fixture.writeLock("versions.lock.yaml", lock)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		stdout, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")

		digest, err := lockfile.Digest(lock)
		if err != nil {
			t.Fatal(err)
		}

		want := fmt.Sprintf(
			"artifact cache ready: %s\n  lock %s pins 0 artifact(s) and 0 OCI image(s)\n",
			generation,
			digest,
		)
		if code != 0 || stderr != "" || stdout != want {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("verify reports json", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lock := []byte(legacyCacheEmptyLock)
		lockPath := fixture.writeLock("versions.lock.yaml", lock)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		stdout, stderr, code := fixture.run(
			nil,
			legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify", "--output", "json",
		)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		var report struct {
			OK        bool     `json:"ok"`
			CacheDir  string   `json:"cache_dir"`
			LockSHA   string   `json:"lock_sha256"`
			Artifacts int      `json:"artifacts"`
			Images    int      `json:"oci_images"`
			Problems  []string `json:"problems"`
		}
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("invalid JSON %q: %v", stdout, err)
		}

		if !report.OK || report.CacheDir != generation || len(report.Problems) != 0 ||
			report.Artifacts != 0 || report.Images != 0 || report.LockSHA != filepath.Base(generation) {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("verify refuses a missing generation", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath := fixture.writeLock("versions.lock.yaml", []byte(legacyCacheEmptyLock))
		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		stdout, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || stdout != "" ||
			!strings.Contains(stderr, "cache directory is missing") ||
			strings.Contains(stderr, "panicked") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		legacyCacheAssertAbsent(t, fixture.isolated)
	})

	t.Run("verify reports a missing completion marker", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.sampleArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)

		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		if err := os.Remove(filepath.Join(generation, "complete.json")); err != nil {
			t.Fatal(err)
		}

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || !strings.Contains(stderr, "missing cache metadata: complete.json") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("verify reports a missing artifact", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.sampleArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		artifact := filepath.Join(generation, "manifests", "sample.yaml")

		if data, err := os.ReadFile(artifact); err != nil || string(data) != "abc" {
			t.Fatalf("artifact = %q, %v", data, err)
		}

		if err := os.Remove(artifact); err != nil {
			t.Fatal(err)
		}

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || !strings.Contains(stderr, "missing artifact: sample (manifests/sample.yaml)") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("verify reports a checksum mismatch", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.sampleArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		legacyCacheWriteFile(t, filepath.Join(generation, "manifests", "sample.yaml"), []byte("tampered"))

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || !strings.Contains(stderr, "checksum mismatch: sample (manifests/sample.yaml)") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("verify reports an inventory mismatch", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.sampleArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		legacyCacheWriteFile(t, filepath.Join(generation, "artifacts.json"), []byte("[]\n"))

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || !strings.Contains(stderr, "artifacts.json does not match the active lock inventory") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("verify reports malformed metadata", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.sampleArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		legacyCacheWriteFile(t, filepath.Join(generation, "artifacts.json"), []byte("not json"))

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 || !strings.Contains(stderr, "invalid artifacts.json") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("verify reports an invalid oci layout", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath, lock := fixture.ociArtifact(t)
		_ = fixture.populateLock(t, "populate.yaml", lockPath)
		generation := legacyCacheGeneration(t, fixture.isolated, lock)
		layout := filepath.Join(generation, "oci", "kind-node")
		legacyCacheWriteFile(
			t,
			filepath.Join(layout, "oci-layout"),
			[]byte("{\"imageLayoutVersion\":\"9.9.9\"}\n"),
		)
		legacyCacheWriteFile(t, filepath.Join(layout, "index.json"), []byte("{\"manifests\":[]}\n"))

		verifyCfg := fixture.writeConfig("verify.yaml", lockPath, fixture.isolated)

		_, stderr, code := fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 1 ||
			!strings.Contains(stderr, "invalid OCI layout marker for kind-node") ||
			!strings.Contains(stderr, "OCI index for kind-node must contain exactly one manifest") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("prune on an empty cache is a no-op", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		lockPath := fixture.writeLock("versions.lock.yaml", []byte(legacyCacheEmptyLock))
		cfg := fixture.writeConfig("config.yaml", lockPath, fixture.cacheRoot)

		stdout, stderr, code := fixture.run(
			nil,
			legacyCacheConfigFlag, cfg, "--quiet", legacyCacheCommand, "prune", "--isolated-root", fixture.isolated,
		)

		want := "no stale cache generations under " + filepath.Join(fixture.isolated, "locks") + "\n"
		if code != 0 || stderr != "" || stdout != want {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		legacyCacheAssertAbsent(t, fixture.isolated)
	})

	t.Run("prune handles verified stale generations and refuses unverified ones", func(t *testing.T) {
		fixture := newLegacyCacheCLI(t, binary)
		data := []byte("artifact")
		legacyCacheWriteFile(t, filepath.Join(fixture.mirror, "files", "a"), data)
		oldLock := legacyCacheArtifactLock("old", "files/a", "https://example.invalid/a", data)
		activeLock := legacyCacheArtifactLock("active", "files/a", "https://example.invalid/a", data)
		oldPath := fixture.writeLock("old.lock.yaml", oldLock)
		activePath := fixture.writeLock("versions.lock.yaml", activeLock)
		_ = fixture.populateLock(t, "old-config.yaml", oldPath)
		cfg := fixture.populateLock(t, "config.yaml", activePath)
		oldGeneration := legacyCacheGeneration(t, fixture.isolated, oldLock)
		activeGeneration := legacyCacheGeneration(t, fixture.isolated, activeLock)
		oldDigest := filepath.Base(oldGeneration)

		stdout, stderr, code := fixture.run(
			nil,
			legacyCacheConfigFlag, cfg, "--quiet", "--dry-run", legacyCacheCommand, "prune", "--isolated-root", fixture.isolated,
		)
		if code != 0 || stderr != "" || stdout != "would remove locks/"+oldDigest+"\n" {
			t.Fatalf("dry-run code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		if _, err := os.Stat(oldGeneration); err != nil {
			t.Fatalf("dry run removed stale generation: %v", err)
		}

		stdout, stderr, code = fixture.run(
			nil,
			legacyCacheConfigFlag, cfg, "--quiet", legacyCacheCommand, "prune", "--isolated-root", fixture.isolated,
		)
		if code != 0 || stderr != "" || stdout != "removed locks/"+oldDigest+"\n" {
			t.Fatalf("prune code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		legacyCacheAssertAbsent(t, oldGeneration)

		if _, err := os.Stat(activeGeneration); err != nil {
			t.Fatalf("active generation removed: %v", err)
		}

		verifyCfg := fixture.writeConfig("verify.yaml", activePath, fixture.isolated)

		stdout, stderr, code = fixture.run(nil, legacyCacheConfigFlag, verifyCfg, "--quiet", legacyCacheCommand, "verify")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "artifact cache ready") {
			t.Fatalf("verify code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		unverified := filepath.Join(fixture.isolated, "locks", strings.Repeat("0", 64))
		legacyCacheWriteFile(t, filepath.Join(unverified, "stale"), []byte("old"))

		stdout, stderr, code = fixture.run(
			nil,
			legacyCacheConfigFlag, cfg, "--quiet", legacyCacheCommand, "prune", "--isolated-root", fixture.isolated,
		)
		if code == 0 || stdout != "" || !strings.Contains(stderr, "lock.json") {
			t.Fatalf("unverified refusal code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		if got := legacyCacheReadFile(t, filepath.Join(unverified, "stale")); string(got) != "old" {
			t.Fatalf("unverified entry changed: %q", got)
		}

		if _, err := os.Stat(activeGeneration); err != nil {
			t.Fatalf("active generation removed after refusal: %v", err)
		}
	})
}

func buildLegacyCacheBinary(t *testing.T) string {
	t.Helper()

	binary := filepath.Join(t.TempDir(), "k8labs")
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")
	build.Dir = repositoryRoot(t)

	build.Env = append(os.Environ(), "GOMAXPROCS=2")

	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build k8labs: %v: %s", err, out)
	}

	return binary
}

func newLegacyCacheCLI(t *testing.T, binary string) *legacyCacheCLI {
	t.Helper()

	dir := t.TempDir()
	fixture := &legacyCacheCLI{
		t:         t,
		binary:    binary,
		dir:       dir,
		home:      filepath.Join(dir, "home"),
		lab:       filepath.Join(dir, "lab"),
		mirror:    filepath.Join(dir, "mirror"),
		cacheRoot: filepath.Join(dir, "active-cache"),
		isolated:  filepath.Join(dir, "isolated-cache"),
	}

	for _, path := range []string{
		fixture.home,
		filepath.Join(fixture.home, ".cache"),
		filepath.Join(fixture.home, ".config"),
		filepath.Join(fixture.home, ".local", "state"),
		fixture.lab,
		fixture.mirror,
	} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	legacyCacheWriteFile(
		t,
		filepath.Join(fixture.lab, "cluster.yaml"),
		[]byte("apiVersion: v1\nkind: List\nitems: []\n"),
	)

	return fixture
}

func (f *legacyCacheCLI) run(extraEnv []string, args ...string) (stdout, stderr string, code int) {
	f.t.Helper()

	cmd := exec.Command(f.binary, args...)
	cmd.Dir = f.lab
	cmd.Env = legacyCacheEnvironment(f.home, extraEnv...)

	var out, errOut bytes.Buffer

	cmd.Stdout = &out
	cmd.Stderr = &errOut

	err := cmd.Run()
	if err == nil {
		return out.String(), errOut.String(), 0
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.String(), errOut.String(), exitErr.ExitCode()
	}

	f.t.Fatalf("run k8labs %v: %v", args, err)

	return "", "", -1
}

func legacyCacheEnvironment(home string, extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+4)

	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")

		switch name {
		case legacyEnvHome, legacyEnvXDGConfig, legacyEnvXDGCache, legacyEnvXDGState, legacyEnvCacheRoot, "OFFLINE":
			continue
		default:
			env = append(env, entry)
		}
	}

	env = append(
		env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
	)

	return append(env, extra...)
}

func (f *legacyCacheCLI) writeConfig(name, lockPath, cacheRoot string) string {
	f.t.Helper()

	text := string(readInput(f.t, "k8labs.yaml"))
	text = strings.Replace(text, "cache_root: ~/.cache/k8labs", "cache_root: "+cacheRoot, 1)
	text = strings.Replace(text, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
	text = strings.Replace(
		text,
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(f.lab, "cluster.yaml"),
		1,
	)

	path := filepath.Join(f.lab, name)
	legacyCacheWriteFile(f.t, path, []byte(text))

	return path
}

func (f *legacyCacheCLI) writeLock(name string, data []byte) string {
	f.t.Helper()

	path := filepath.Join(f.lab, name)
	legacyCacheWriteFile(f.t, path, data)

	return path
}

func (f *legacyCacheCLI) populateLock(t *testing.T, configName, lockPath string) string {
	t.Helper()

	cfg := f.writeConfig(configName, lockPath, f.cacheRoot)

	stdout, stderr, code := f.run(
		nil,
		legacyCacheConfigFlag, cfg, "--quiet", legacyCacheCommand, legacyCachePopulate,
		"--isolated-root", f.isolated, "--source-dir", f.mirror,
	)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "artifact cache ready: ") {
		t.Fatalf("populate code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	return cfg
}

func (f *legacyCacheCLI) sampleArtifact(t *testing.T) (lockPath string, lock []byte) {
	t.Helper()

	data := []byte("abc")
	legacyCacheWriteFile(t, filepath.Join(f.mirror, "manifests", "sample.yaml"), data)
	lock = legacyCacheArtifactLock("sample", "manifests/sample.yaml", "https://example.com/sample.yaml", data)

	return f.writeLock("versions.lock.yaml", lock), lock
}

func (f *legacyCacheCLI) ociArtifact(t *testing.T) (lockPath string, lock []byte) {
	t.Helper()

	layout := filepath.Join(f.mirror, "oci", "kind-node")
	manifestDigest := legacyCacheWriteOCILayout(t, layout, "linux/amd64")
	image := fmt.Sprintf(
		"oci_images:\n  - id: kind-node\n    cache_path: oci/kind-node\n    reference: \"kindest/node:v1.37.0@%s\"\n    platform: linux/amd64",
		manifestDigest,
	)
	lock = []byte(strings.Replace(legacyCacheEmptyLock, "oci_images: []", image, 1))

	return f.writeLock("versions.lock.yaml", lock), lock
}

func legacyCacheArtifactLock(id, cachePath, url string, data []byte) []byte {
	sum := sha256.Sum256(data)
	body := fmt.Sprintf(
		"  - id: %s\n    cache_path: %s\n    sha256: %q\n    url: %q\n",
		id,
		cachePath,
		hex.EncodeToString(sum[:]),
		url,
	)

	return []byte(strings.Replace(legacyCacheEmptyLock, "\nartifacts: []\n", "\nartifacts:\n"+body, 1))
}

func legacyCacheWriteOCILayout(t *testing.T, layout, platform string) string {
	t.Helper()

	osName, arch, ok := strings.Cut(platform, "/")
	if !ok {
		t.Fatalf("invalid platform %q", platform)
	}

	config := []byte(fmt.Sprintf(`{"os":%q,"architecture":%q}`, osName, arch))
	layerDigest := legacyCacheWriteBlob(t, layout, []byte("layer-bytes"))
	configDigest := legacyCacheWriteBlob(t, layout, config)
	manifest := []byte(fmt.Sprintf(
		`{"config":{"digest":%q},"layers":[{"digest":%q}]}`,
		configDigest,
		layerDigest,
	))
	manifestDigest := legacyCacheWriteBlob(t, layout, manifest)
	legacyCacheWriteFile(
		t,
		filepath.Join(layout, "index.json"),
		[]byte(fmt.Sprintf(`{"manifests":[{"digest":%q}]}`, manifestDigest)),
	)
	legacyCacheWriteFile(t, filepath.Join(layout, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`))

	return manifestDigest
}

func legacyCacheWriteBlob(t *testing.T, layout string, data []byte) string {
	t.Helper()

	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:])
	legacyCacheWriteFile(t, filepath.Join(layout, "blobs", "sha256", name), data)

	return "sha256:" + name
}

func legacyCacheWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func legacyCacheReadFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func legacyCacheGeneration(t *testing.T, root string, lock []byte) string {
	t.Helper()

	digest, err := lockfile.Digest(lock)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, "locks", digest)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("generation %s: %v", path, err)
	}

	return path
}

func legacyCacheAssertAbsent(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("path %s exists: %v", path, err)
	}
}
