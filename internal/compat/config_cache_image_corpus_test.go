package compat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cache"
)

const (
	corpusKubeVersion       = "v1.37.0"
	corpusInvalidLockPrefix = "lock file error: invalid "
	corpusHomeEnv           = "HOME"
	corpusCacheRootEnv      = "K8LABS_CACHE_ROOT"
	corpusXDGCacheEnv       = "XDG_CACHE_HOME"
	corpusCompleteMetadata  = "complete.json"
	corpusChecksumsMetadata = "checksums.txt"
	corpusLockMetadata      = "lock.json"
)

const corpusMinimalConfig = `schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
`

func writeCorpusFile(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigCorpusKeysAndInvalidUTF8CLI(t *testing.T) {
	t.Run("invalid UTF-8 is a read failure", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "k8labs.yaml")
		writeCorpusFile(t, cfg, []byte("schema_version: 1\n# \xff\n"))

		stdout, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCluster, commandList)

		want := "configuration error: failed to read " + cfg
		if err == nil || err.Error() != want || stdout != "" || stderr != "" {
			t.Fatalf("stdout=%q stderr=%q err=%v, want %q", stdout, stderr, err, want)
		}
	})

	t.Run("non-string struct key rejected", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "k8labs.yaml")
		writeCorpusFile(
			t,
			cfg,
			[]byte(
				"schema_version: 1\nnull: x\ndefault_cluster: k8labs\nclusters:\n  k8labs:\n    kubernetes_version: v1.37.0\n    control_plane: {cpu: 1, ram: 1, disk: 1}\n",
			),
		)

		_, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCluster, commandList)
		if err == nil || err.Error() != "configuration error: invalid "+cfg {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("cluster map scalar keys and collisions", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "k8labs.yaml")
		body := compatBaseConfig(t)
		entries := `clusters:
  1:
    kubernetes_version: v1.36.0
    control_plane: {cpu: 1, ram: 1, disk: 1}
  "1":
    kubernetes_version: v1.37.0
    control_plane: {cpu: 1, ram: 1, disk: 1}
  null:
    kubernetes_version: v1.37.0
    control_plane: {cpu: 1, ram: 1, disk: 1}
  k8labs:
`
		body = strings.Replace(body, "clusters:\n  k8labs:\n", entries, 1)
		writeCorpusFile(t, cfg, []byte(body))

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandList,
			outputFlagName,
			jsonFormat,
		)
		if err != nil {
			t.Fatal(err)
		}

		var entriesOut []listEntry
		if err := json.Unmarshal([]byte(stdout), &entriesOut); err != nil {
			t.Fatal(err)
		}

		names := make([]string, 0, len(entriesOut))
		versions := map[string]string{}

		for _, entry := range entriesOut {
			names = append(names, entry.Name)
			versions[entry.Name] = entry.KubernetesVersion
		}

		want := []string{"1", "k8labs", "null"}
		if !slices.Equal(names, want) || versions["1"] != corpusKubeVersion || versions["null"] != corpusKubeVersion {
			t.Fatalf("entries = %+v", entriesOut)
		}
	})

	t.Run("duplicate cluster map entry keeps last", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "k8labs.yaml")
		body := compatBaseConfig(t)
		body = strings.Replace(
			body,
			"clusters:\n  k8labs:\n",
			"clusters:\n  k8labs:\n    kubernetes_version: v1.36.0\n    control_plane: {cpu: 9, ram: 9, disk: 9}\n  k8labs:\n",
			1,
		)
		writeCorpusFile(t, cfg, []byte(body))

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandList,
			outputFlagName,
			jsonFormat,
		)
		if err != nil {
			t.Fatal(err)
		}

		var entries []listEntry
		if err := json.Unmarshal([]byte(stdout), &entries); err != nil {
			t.Fatal(err)
		}

		if len(entries) != 1 || entries[0].KubernetesVersion != corpusKubeVersion || entries[0].Workers != 2 {
			t.Fatalf("entries = %+v", entries)
		}
	})

	t.Run("duplicate struct and build fields", func(t *testing.T) {
		dir := t.TempDir()

		duplicateStruct := compatBaseConfig(t)
		duplicateStruct = strings.Replace(
			duplicateStruct,
			"    namespace: default\n",
			"    namespace: default\n    namespace: other\n",
			1,
		)
		structCfg := filepath.Join(dir, "struct.yaml")
		writeCorpusFile(t, structCfg, []byte(duplicateStruct))

		if _, _, err := executeCompatCLI(quietFlag, configFlag, structCfg, commandCluster, commandList); err == nil ||
			err.Error() != "configuration error: invalid "+structCfg {
			t.Fatalf("duplicate struct error = %v", err)
		}

		duplicateBuild := compatBaseConfig(t)
		duplicateBuild = strings.Replace(
			duplicateBuild,
			"    prepare: scripts/prepare-esp-image.sh\n",
			"    prepare: scripts/prepare-esp-image.sh\n    unknown_a: 1\n    unknown_a: 2\n    nested: {x: 1, x: 2}\n",
			1,
		)
		buildCfg := filepath.Join(dir, "build.yaml")
		writeCorpusFile(t, buildCfg, []byte(duplicateBuild))

		if _, _, err := executeCompatCLI(quietFlag, configFlag, buildCfg, commandCluster, commandList); err != nil {
			t.Fatalf("duplicate unknown build keys rejected: %v", err)
		}

		duplicateOnly := compatBaseConfig(t)
		duplicateOnly = strings.Replace(
			duplicateOnly,
			"    only: cloud-hypervisor.base\n",
			"    only: first\n    only: second\n",
			1,
		)
		onlyCfg := filepath.Join(dir, "only.yaml")
		writeCorpusFile(t, onlyCfg, []byte(duplicateOnly))

		if _, _, err := executeCompatCLI(quietFlag, configFlag, onlyCfg, commandCluster, commandList); err == nil {
			t.Fatal("duplicate known build field accepted")
		}
	})
}

func TestConfigCorpusEnvDefaultsAndDiscoveryCLI(t *testing.T) {
	t.Run("cache root environment precedence", func(t *testing.T) {
		dir := t.TempDir()
		home := filepath.Join(dir, "home")
		lockPath := filepath.Join(dir, "versions.lock.yaml")
		lock := string(compatLockYAML("a", "files/a", []byte("artifact")))
		writeCorpusFile(t, lockPath, []byte(lock))

		cfg := filepath.Join(dir, "k8labs.yaml")
		body := `schema_version: 1
default_cluster: k8labs
management:
  lock_file: ` + lockPath + `
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane: {cpu: 1, ram: 1, disk: 1}
`
		writeCorpusFile(t, cfg, []byte(body))

		run := func(t *testing.T, env map[string]string, unset ...string) (string, error) {
			t.Helper()

			restore := map[string]*string{}

			for _, key := range append([]string{corpusHomeEnv, corpusCacheRootEnv, corpusXDGCacheEnv}, unset...) {
				if _, seen := restore[key]; seen {
					continue
				}

				old, ok := os.LookupEnv(key)
				restore[key] = nil

				if ok {
					value := old
					restore[key] = &value
				}
			}

			t.Cleanup(func() {
				for key, value := range restore {
					if value == nil {
						_ = os.Unsetenv(key)

						continue
					}

					_ = os.Setenv(key, *value)
				}
			})

			_ = os.Setenv(corpusHomeEnv, home)
			_ = os.Unsetenv(corpusCacheRootEnv)
			_ = os.Unsetenv(corpusXDGCacheEnv)

			for key, value := range env {
				if value == "" {
					_ = os.Unsetenv(key)
				} else {
					_ = os.Setenv(key, value)
				}
			}

			stdout, _, err := executeCompatCLI(
				quietFlag,
				configFlag,
				cfg,
				commandCache,
				verifyCommand,
				outputFlagName,
				jsonFormat,
			)

			return stdout, err
		}

		stdout, err := run(t, map[string]string{
			corpusCacheRootEnv: filepath.Join(home, "k8-root"),
			corpusXDGCacheEnv:  filepath.Join(home, "xdg-cache"),
		})
		if err == nil || !strings.Contains(stdout, filepath.Join(home, "k8-root", "locks")) {
			t.Fatalf("K8LABS_CACHE_ROOT stdout=%q err=%v", stdout, err)
		}

		stdout, err = run(t, map[string]string{corpusXDGCacheEnv: filepath.Join(home, "xdg-cache")})
		if err == nil || !strings.Contains(stdout, filepath.Join(home, "xdg-cache", "k8labs", "locks")) {
			t.Fatalf("XDG_CACHE_HOME stdout=%q err=%v", stdout, err)
		}

		stdout, err = run(t, map[string]string{
			corpusCacheRootEnv: "relative-root",
			corpusXDGCacheEnv:  filepath.Join(home, "xdg-cache"),
		})
		if err == nil || !strings.Contains(stdout, filepath.Join(home, "xdg-cache", "k8labs", "locks")) {
			t.Fatalf("relative K8LABS_CACHE_ROOT stdout=%q err=%v", stdout, err)
		}

		_, err = run(t, map[string]string{corpusHomeEnv: ""})
		if err == nil || !strings.Contains(err.Error(), "HOME is not set") {
			t.Fatalf("HOME unset error = %v", err)
		}
	})

	t.Run("discovery walks upwards", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "k8labs.yaml")
		writeCorpusFile(t, cfg, []byte(corpusMinimalConfig))

		nested := filepath.Join(dir, "a", "b")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}

		t.Chdir(nested)

		stdout, _, err := executeCompatCLI(quietFlag, commandCluster, commandList)
		if err != nil || !strings.Contains(stdout, "1 cluster(s) configured") {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}
	})
}

func runCorpusCacheVerify(
	t *testing.T,
	lockText []byte,
	extraArgs ...string,
) (stdoutResult, stderrResult string, resultErr error) {
	t.Helper()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, "versions.lock.yaml")
	writeCorpusFile(t, lockPath, lockText)

	cfg := compatBaseConfig(t)
	cfg = strings.Replace(cfg, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
	cfg = strings.Replace(cfg, "cache_root: ~/.cache/k8labs", "cache_root: "+filepath.Join(dir, "cache"), 1)
	cfgPath := writeCompatConfig(t, dir, "k8labs.yaml", cfg)

	args := make([]string, 0, len(extraArgs)+5)
	args = append(args, quietFlag, configFlag, cfgPath, commandCache, verifyCommand)
	args = append(args, extraArgs...)

	return executeCompatCLI(args...)
}

func TestLockCorpusErrorsAndCanonicalDigestCLI(t *testing.T) {
	baseLock := string(compatLockYAML("a", "files/a", []byte("artifact")))
	digest := strings.Repeat("a", 64)
	imageLock := strings.Replace(
		baseLock,
		"oci_images: []",
		`oci_images:
  - id: " "
    cache_path: oci/image
    reference: "kindest/node:v1.37.0@sha256:`+digest+`"
    platform: linux/amd64`,
		1,
	)

	cases := []struct {
		name       string
		lock       func(lockPath string) []byte
		wantPrefix string
		wantSuffix string
	}{
		{
			name:       "byte order mark",
			lock:       func(string) []byte { return append([]byte{0xEF, 0xBB, 0xBF}, []byte(baseLock)...) },
			wantPrefix: "lock file error: failed to parse ",
		},
		{
			name:       "invalid UTF-8",
			lock:       func(string) []byte { return []byte("schema_version: 2\n# \xff\n") },
			wantPrefix: "lock file error: failed to read ",
		},
		{
			name:       "top-level non-string key",
			lock:       func(string) []byte { return []byte(baseLock + "1: x\n") },
			wantPrefix: corpusInvalidLockPrefix,
		},
		{
			name: "nested non-string key",
			lock: func(string) []byte {
				return []byte(strings.Replace(baseLock, "fedora:\n", "fedora:\n  1: x\n", 1))
			},
			wantPrefix: corpusInvalidLockPrefix,
		},
		{
			name: "provider version hardening",
			lock: func(string) []byte {
				return []byte(strings.Replace(baseLock, "version: v0.3.17", "version: v0.3.18", 1))
			},
			wantPrefix: corpusInvalidLockPrefix,
			wantSuffix: "\n  - cluster_api_hypervisor.version must be v0.3.17, v0.3.19, v0.3.22, v0.3.23 or v0.3.24",
		},
		{
			name: "mutable reference hardening",
			lock: func(string) []byte {
				return []byte(strings.Replace(
					baseLock,
					"ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:",
					"ghcr.io/moeryomenko/cluster-api-hypervisor:latest@sha256:",
					1,
				))
			},
			wantPrefix: corpusInvalidLockPrefix,
			wantSuffix: "\n  - mutable reference: ghcr.io/moeryomenko/cluster-api-hypervisor:latest@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10",
		},
		{
			name: "null oci list hardening",
			lock: func(string) []byte {
				return []byte(strings.Replace(baseLock, "oci_images: []", "oci_images: null", 1))
			},
			wantPrefix: corpusInvalidLockPrefix,
			wantSuffix: "\n  - lock.oci_images must be a list",
		},
		{
			name:       "inventory whitespace image id",
			lock:       func(string) []byte { return []byte(imageLock) },
			wantPrefix: "cache error: lock.oci_images[0].id must be a non-empty string",
		},
		{
			name: "inventory empty repository",
			lock: func(string) []byte {
				text := strings.Replace(imageLock, `id: " "`, "id: image", 1)
				text = strings.Replace(text, "kindest/node:v1.37.0@sha256:", "@sha256:", 1)

				return []byte(text)
			},
			wantPrefix: "cache error: lock.oci_images[0].reference must be pinned by a sha256 digest",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			lockPath := filepath.Join(dir, "versions.lock.yaml")
			writeCorpusFile(t, lockPath, tc.lock(lockPath))

			cfg := compatBaseConfig(t)
			cfg = strings.Replace(cfg, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
			cfg = strings.Replace(cfg, "cache_root: ~/.cache/k8labs", "cache_root: "+filepath.Join(dir, "cache"), 1)
			cfgPath := writeCompatConfig(t, dir, "k8labs.yaml", cfg)

			stdout, stderr, err := executeCompatCLI(
				quietFlag,
				configFlag,
				cfgPath,
				commandCache,
				verifyCommand,
			)

			want := tc.wantPrefix + tc.wantSuffix
			if tc.wantSuffix == "" && tc.wantPrefix == "lock file error: failed to parse " ||
				tc.wantPrefix == "lock file error: failed to read " ||
				tc.wantPrefix == corpusInvalidLockPrefix {
				want = tc.wantPrefix + lockPath + tc.wantSuffix
			}

			if err == nil || err.Error() != want || stdout != "" || stderr != "" {
				t.Fatalf("stdout=%q stderr=%q err=%v, want %q", stdout, stderr, err, want)
			}
		})
	}

	t.Run("complex custom mapping keys keep legacy digest", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(compatRepoRoot(t), "versions.lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}

		raw = append(
			raw,
			[]byte("x_extra: {{z: 1, a: 2}: value}\nx_custom: {!foo bar: 1}\nx_collision: {\"1\": first, 1: second}\n")...)
		stdout, _, _ := runCorpusCacheVerify(t, raw, outputFlagName, jsonFormat)

		var report cacheVerifyReport
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("JSON %q: %v", stdout, err)
		}

		const wantDigest = "1eb7326e3ccb4d5fb6df17776fee4cf89624012a4a1dffd71438d4ecb24c03b9"
		if report.LockSHA != wantDigest || len(report.Problems) != 1 ||
			!strings.Contains(report.Problems[0], "cache directory is missing") {
			t.Fatalf("report = %+v", report)
		}
	})
}

func populatedCorpusCache(t *testing.T) (fixture compatCacheFixture, generation string) {
	t.Helper()

	fixture = newCompatCacheFixture(t, "a")
	populateCfg := fixture.config(t, "populate-corpus.yaml", "")

	stdout, stderr, err := executeCompatCLI(
		quietFlag,
		configFlag,
		populateCfg,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
		sourceDirFlag,
		fixture.mirror,
	)

	inv, invErr := cache.ReadInventory(fixture.lock)
	if invErr != nil {
		t.Fatal(invErr)
	}

	generation = inv.Directory(fixture.root)
	if err != nil || stdout != "artifact cache ready: "+generation+"\n" || stderr != "" {
		t.Fatalf("populate stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	return fixture, generation
}

func TestCacheCorpusEdgeOutputsCLI(t *testing.T) {
	t.Run("generation ENOTDIR is missing", func(t *testing.T) {
		fixture, generation := populatedCorpusCache(t)
		cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)

		if err := os.RemoveAll(generation); err != nil {
			t.Fatal(err)
		}

		writeCorpusFile(t, generation, []byte("x"))

		stdout, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
		wantErr := "cache error: cache " + generation + " is not usable: 1 problem(s)"

		wantStderr := "ERROR: cache directory is missing: " + generation + "\n"
		if err == nil || err.Error() != wantErr || stdout != "" || stderr != wantStderr {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("cache root and locks files are missing directories", func(t *testing.T) {
		for _, which := range []string{"root", "locks"} {
			t.Run(which, func(t *testing.T) {
				fixture, generation := populatedCorpusCache(t)
				cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)

				target := fixture.root
				if which == "locks" {
					target = filepath.Join(fixture.root, "locks")
				}

				if err := os.RemoveAll(target); err != nil {
					t.Fatal(err)
				}

				writeCorpusFile(t, target, []byte("x"))

				_, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
				if err == nil || err.Error() != "cache error: cache "+generation+" is not usable: 1 problem(s)" ||
					!strings.Contains(stderr, "ERROR: cache directory is missing: "+generation) {
					t.Fatalf("stderr=%q err=%v", stderr, err)
				}
			})
		}
	})

	t.Run("completion marker schema values", func(t *testing.T) {
		for _, schema := range []string{"0", "2"} {
			t.Run("schema "+schema, func(t *testing.T) {
				fixture, generation := populatedCorpusCache(t)
				cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)
				path := filepath.Join(generation, corpusCompleteMetadata)

				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				var marker map[string]any
				if err := json.Unmarshal(data, &marker); err != nil {
					t.Fatal(err)
				}

				var version int
				if _, err := fmt.Sscanf(schema, "%d", &version); err != nil {
					t.Fatal(err)
				}

				marker["schema_version"] = version

				updated, err := json.Marshal(marker)
				if err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, updated, 0o600); err != nil {
					t.Fatal(err)
				}

				stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
				if err != nil || !strings.Contains(stdout, "artifact cache ready: "+generation) {
					t.Fatalf("stdout=%q err=%v", stdout, err)
				}
			})
		}

		fixture, generation := populatedCorpusCache(t)

		cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)
		if err := os.WriteFile(filepath.Join(generation, corpusCompleteMetadata), []byte(`{"artifact_count":1}`), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
		if err == nil || !strings.Contains(stderr, "ERROR: invalid complete.json:") {
			t.Fatalf("stderr=%q err=%v", stderr, err)
		}
	})

	t.Run("unreadable artifact and checksums are errors", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permission bits are not enforced for root")
		}

		fixture, generation := populatedCorpusCache(t)
		cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)

		artifactPath := filepath.Join(generation, "files", "a")
		if err := os.Chmod(artifactPath, 0o000); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)

		want := "failed to read " + artifactPath + "\n  caused by: Permission denied (os error 13)"
		if err == nil || err.Error() != want || stdout != "" || stderr != "" {
			t.Fatalf("artifact stdout=%q stderr=%q err=%v, want %q", stdout, stderr, err, want)
		}

		checksumsPath := filepath.Join(generation, corpusChecksumsMetadata)

		if err := os.Chmod(artifactPath, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := os.Chmod(checksumsPath, 0o000); err != nil {
			t.Fatal(err)
		}

		_, stderr, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)

		want = "failed to read " + checksumsPath + "\n  caused by: Permission denied (os error 13)"
		if err == nil || err.Error() != want || stderr != "" {
			t.Fatalf("checksums stderr=%q err=%v, want %q", stderr, err, want)
		}
	})

	t.Run("symlink and digest hardening divergences", func(t *testing.T) {
		fixture, generation := populatedCorpusCache(t)
		cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)
		artifactPath := filepath.Join(generation, "files", "a")

		target := filepath.Join(generation, "real-file")
		if err := os.Rename(artifactPath, target); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(target, artifactPath); err != nil {
			t.Fatal(err)
		}

		_, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
		if err == nil || !strings.Contains(stderr, "ERROR: missing artifact: a (files/a)") {
			t.Fatalf("symlink artifact stderr=%q err=%v", stderr, err)
		}

		lockPath := filepath.Join(generation, corpusLockMetadata)
		if err := os.Remove(lockPath); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(lockPath, []byte("{\"schema_version\":2}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
		if err == nil || !strings.Contains(stderr, "ERROR: lock.json does not match the active lock: lock digest mismatch") {
			t.Fatalf("lock digest stderr=%q err=%v", stderr, err)
		}
	})

	t.Run("json precedence and populate prune guards", func(t *testing.T) {
		fixture, generation := populatedCorpusCache(t)
		cfg := fixture.config(t, "verify-corpus.yaml", fixture.root)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			cfg,
			commandCache,
			verifyCommand,
			outputFlagName,
			tableFormat,
		)

		var report cacheVerifyReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || !report.OK {
			t.Fatalf("json precedence stdout=%q err=%v", stdout, err)
		}

		guardCfg := fixture.config(t, "guard-corpus.yaml", "")

		for _, verb := range []string{cachePopulateCommand, pruneVerb} {
			want := "cache error: --isolated-root is required for pruning"
			if verb == cachePopulateCommand {
				want = "cache error: --isolated-root is required for local population"
			}

			if _, _, err := executeCompatCLI(
				quietFlag,
				configFlag,
				guardCfg,
				commandCache,
				verb,
			); err == nil || err.Error() != want {
				t.Fatalf("%s error = %v, want %q", verb, err, want)
			}
		}

		if _, _, err := executeCompatCLI(
			quietFlag,
			"--offline",
			configFlag,
			guardCfg,
			commandCache,
			cachePopulateCommand,
			isolatedRootFlag,
			fixture.root,
			sourceDirFlag,
			fixture.mirror,
		); err == nil || err.Error() != "cache error: OFFLINE=1 forbids cache population from the network" {
			t.Fatalf("offline populate error = %v", err)
		}

		if err := os.RemoveAll(fixture.mirror); err != nil {
			t.Fatal(err)
		}

		stdout, _, err = executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			guardCfg,
			commandCache,
			cachePopulateCommand,
			isolatedRootFlag,
			fixture.root,
			dryRunFlag,
		)

		wantDry := `{"directory":"` + generation + `","dry_run":true,"reused":true,"mutation":false}` + "\n"
		if err != nil || stdout != wantDry {
			t.Fatalf("dry-run populate stdout=%q err=%v, want %q", stdout, err, wantDry)
		}

		stdout, _, err = executeCompatCLI(
			quietFlag,
			configFlag,
			guardCfg,
			commandCache,
			"prune",
			isolatedRootFlag,
			fixture.root,
			dryRunFlag,
		)
		if err != nil || stdout != "no stale cache generations under "+filepath.Join(fixture.root, "locks")+"\n" {
			t.Fatalf("prune dry-run stdout=%q err=%v", stdout, err)
		}
	})
}

func imageCorpusConfig(t *testing.T, dir, baseImage, firmware string) string {
	t.Helper()

	text := compatBaseConfig(t)
	text = strings.Replace(text, "base_image: build/k8labs-base.qcow2", "base_image: "+baseImage, 1)
	text = strings.Replace(text, "firmware: build/CLOUDHV.fd", "firmware: "+firmware, 1)

	return writeCompatConfig(t, dir, "image-corpus.yaml", text)
}

func TestImageCorpusOddNamesENOTDIRAndPrecedence(t *testing.T) {
	t.Run("hidden and odd extension names", func(t *testing.T) {
		dir := t.TempDir()

		imageDir := filepath.Join(dir, "images")
		for name, body := range map[string]string{
			".qcow2":         "hidden-only",
			".hidden.qcow2":  "hid",
			"z..qcow2":       "z",
			"a.QCOW2":        "upper",
			"sub.qcow2.bak":  "bak",
			".hidden.qcow2x": "x",
		} {
			writeCompatFile(t, filepath.Join(imageDir, name), body)
		}

		cfg := imageCorpusConfig(
			t,
			dir,
			filepath.Join(imageDir, "base.qcow2"),
			filepath.Join(imageDir, "firmware.fd"),
		)

		stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandList)

		want := filepath.Join(imageDir, ".hidden.qcow2") + " (3 bytes)\n" +
			filepath.Join(imageDir, "z..qcow2") + " (1 bytes)\n"
		if err != nil || stdout != want {
			t.Fatalf("stdout=%q err=%v, want %q", stdout, err, want)
		}

		onlyHiddenDir := filepath.Join(dir, "only-hidden")
		writeCompatFile(t, filepath.Join(onlyHiddenDir, ".qcow2"), "hidden-only")

		onlyCfg := imageCorpusConfig(
			t,
			dir,
			filepath.Join(onlyHiddenDir, "base.qcow2"),
			filepath.Join(onlyHiddenDir, "firmware.fd"),
		)

		stdout, _, err = executeCompatCLI(quietFlag, configFlag, onlyCfg, commandImage, commandList)
		if err != nil || stdout != "no images under "+onlyHiddenDir+"\n" {
			t.Fatalf("hidden-only stdout=%q err=%v", stdout, err)
		}
	})

	t.Run("parent path is a file", func(t *testing.T) {
		dir := t.TempDir()
		parent := filepath.Join(dir, "build")
		writeCompatFile(t, parent, "not a directory")
		cfg := imageCorpusConfig(t, dir, filepath.Join(parent, "base.qcow2"), filepath.Join(parent, "fw.fd"))

		stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandStatus)

		wantStatus := "base image: " + filepath.Join(parent, "base.qcow2") + " (missing)\n" +
			"firmware:   " + filepath.Join(parent, "fw.fd") + " (missing)\n" +
			"bake image: localhost/k8labs-bake:dev\n"
		if err != nil || stdout != wantStatus {
			t.Fatalf("status stdout=%q err=%v, want %q", stdout, err, wantStatus)
		}

		stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandList)

		wantErr := "failed to read " + parent + "\n  caused by: Not a directory (os error 20)"
		if err == nil || err.Error() != wantErr || stdout != "" {
			t.Fatalf("list stdout=%q err=%v, want %q", stdout, err, wantErr)
		}
	})

	t.Run("json precedence and intentional corrections", func(t *testing.T) {
		dir := t.TempDir()
		imageDir := filepath.Join(dir, "images")
		writeCompatFile(t, filepath.Join(imageDir, "base.qcow2"), "abc")
		writeCompatFile(t, filepath.Join(imageDir, "extra.qcow2"), "12345")
		cfg := imageCorpusConfig(
			t,
			dir,
			filepath.Join(imageDir, "base.qcow2"),
			filepath.Join(imageDir, "firmware.fd"),
		)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			cfg,
			commandImage,
			commandList,
			outputFlagName,
			tableFormat,
		)

		var list struct {
			Directory string      `json:"directory"`
			Images    []imageFile `json:"images"`
		}
		if err != nil || json.Unmarshal([]byte(stdout), &list) != nil || list.Directory != imageDir ||
			len(list.Images) != 2 || list.Images[0].SizeBytes == nil || *list.Images[0].SizeBytes != 3 ||
			list.Images[1].SizeBytes == nil || *list.Images[1].SizeBytes != 5 {
			t.Fatalf("image list json=%q err=%v", stdout, err)
		}

		stdout, _, err = executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandImage,
			commandList,
			outputFlagName,
			tableFormat,
		)

		wantText := filepath.Join(imageDir, "base.qcow2") + " (3 bytes)\n" +
			filepath.Join(imageDir, "extra.qcow2") + " (5 bytes)\n"
		if err != nil || stdout != wantText {
			t.Fatalf("image table=%q err=%v, want %q", stdout, err, wantText)
		}

		stdout, _, err = executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandImage,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)

		var status struct {
			BaseImage imageFile `json:"base_image"`
			Firmware  imageFile `json:"firmware"`
			BakeImage string    `json:"bake_image"`
		}
		if err != nil || json.Unmarshal([]byte(stdout), &status) != nil ||
			!status.BaseImage.Present || status.BaseImage.SizeBytes == nil || *status.BaseImage.SizeBytes != 3 ||
			status.Firmware.Present || status.Firmware.SizeBytes != nil || status.BakeImage == "" {
			t.Fatalf("image status json=%q err=%v", stdout, err)
		}
	})

	t.Run("FIFO and symlink image hardening", func(t *testing.T) {
		dir := t.TempDir()

		imageDir := filepath.Join(dir, "images")
		if err := os.MkdirAll(imageDir, 0o700); err != nil {
			t.Fatal(err)
		}

		fifo := filepath.Join(imageDir, "pipe.qcow2")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}

		cfg := imageCorpusConfig(
			t,
			dir,
			filepath.Join(imageDir, "base.qcow2"),
			filepath.Join(imageDir, "firmware.fd"),
		)

		_, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandList)
		if err == nil || err.Error() != "image path is not a regular file: "+fifo {
			t.Fatalf("fifo list error = %v", err)
		}

		if err := os.Remove(fifo); err != nil {
			t.Fatal(err)
		}

		target := filepath.Join(imageDir, "target.fd")
		writeCompatFile(t, target, "fw")

		baseLink := filepath.Join(imageDir, "base.qcow2")
		if err := os.Symlink(target, baseLink); err != nil {
			t.Fatal(err)
		}

		_, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandStatus)
		if err == nil || err.Error() != "image path is not a regular file: "+baseLink {
			t.Fatalf("symlink status error = %v", err)
		}
	})
}
