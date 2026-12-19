package compat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeValidationLock(t *testing.T, path string, mutate func(string) string) {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(validateParityRoot(t), "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(mutate(string(raw))), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestValidateLockDocumentErrorsMatchLegacy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, path string)
		want   func(lockPath string) string
	}{
		{
			"missing lock file",
			func(t *testing.T, path string) {
				t.Helper()

				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			},
			func(path string) string { return "lock file error: failed to read " + path },
		},
		{
			"malformed yaml",
			func(t *testing.T, path string) {
				t.Helper()

				if err := os.WriteFile(path, []byte("kubernetes: [\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"duplicate key",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string { return raw + "schema_version: 2\n" })
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"multiple documents",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string { return raw + "---\nschema_version: 2\n" })
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"schema version problem",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "schema_version: 2", "schema_version: 1", 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path + "\n  - schema_version 1 is not supported; this build requires 2"
			},
		},
		{
			"kind version problem",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, `  version: "v0.33.0"`, `  version: ""`, 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path + "\n  - kind.version must be a non-empty string"
			},
		},
		{
			"bad provider commit",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw,
						`commit: "9633fede2b0f6c5cec40a93f935e9ae823768a99"`,
						`commit: "main"`, 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path +
					"\n  - cluster_api_hypervisor.commit must be a full lowercase 40-character Git commit"
			},
		},
		{
			"artifact path escapes cache",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw,
						`cache_path: "manifests/cluster-api-v1.14.2-core-components.yaml"`,
						`cache_path: "../escape.yaml"`, 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path +
					"\n  - artifacts[2].cache_path must be a non-empty relative path that stays inside the cache"
			},
		},
		{
			"artifact url must use https",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw,
						`https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/core-components.yaml`,
						`http://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/core-components.yaml`, 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path +
					"\n  - artifacts[2].url must use HTTPS"
			},
		},
		{
			"platform schema error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "platform: linux/amd64", "platform: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
		{
			"release type error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, `release: "44"`, "release: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
		{
			"explicit bool scalar",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, `release: "44"`, "release: !!bool 5", 1)
				})
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"images schema error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "  policy: digest-only", "  policy: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := tempValidationLab(t, nil)
			lockPath := filepath.Join(lab, "versions.lock.yaml")
			tc.mutate(t, lockPath)
			t.Chdir(lab)
			_, _, err := validateParityRun(t, quietFlag, commandValidate)
			requireErrorText(t, err, tc.want(lockPath))
		})
	}
}

func TestCacheVerifyLockErrorsMatchLegacy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, path string)
		want   func(lockPath string) string
	}{
		{
			"duplicate key",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string { return raw + "schema_version: 2\n" })
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"multiple documents",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string { return raw + "---\nschema_version: 2\n" })
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"schema version problem",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "schema_version: 2", "schema_version: 3", 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path + "\n  - schema_version 3 is not supported; this build requires 2"
			},
		},
		{
			"bad provider commit",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw,
						`commit: "9633fede2b0f6c5cec40a93f935e9ae823768a99"`,
						`commit: "main"`, 1)
				})
			},
			func(path string) string {
				return "lock file error: invalid " + path +
					"\n  - cluster_api_hypervisor.commit must be a full lowercase 40-character Git commit"
			},
		},
		{
			"platform schema error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "platform: linux/amd64", "platform: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
		{
			"release type error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, `release: "44"`, "release: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
		{
			"explicit bool scalar",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, `release: "44"`, "release: !!bool 5", 1)
				})
			},
			func(path string) string { return "lock file error: failed to parse " + path },
		},
		{
			"images schema error",
			func(t *testing.T, path string) {
				t.Helper()
				writeValidationLock(t, path, func(raw string) string {
					return strings.Replace(raw, "  policy: digest-only", "  policy: 5", 1)
				})
			},
			func(path string) string { return "lock file error: invalid " + path },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := tempValidationLab(t, nil)
			lockPath := filepath.Join(lab, "versions.lock.yaml")
			tc.mutate(t, lockPath)
			t.Chdir(lab)
			_, _, err := validateParityRun(t, quietFlag, commandCache, verifyCommand)
			requireErrorText(t, err, tc.want(lockPath))
		})
	}
}

func TestConfigNullAndBuildUnknownCLIParity(t *testing.T) {
	root := validateParityRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cfg := filepath.Join(dir, "nullable.yaml")
	text := strings.Replace(string(raw), "    namespace: default", "    namespace: null", 1)

	text = strings.Replace(text, "    kubernetes_version: v1.37.0", "    kubernetes_version: null", 1)
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCluster, commandList)
	if err != nil || stderr != "" || !strings.Contains(stdout, "(null/k8labs) kubernetes null") {
		t.Fatalf("null config stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	buildCfg := filepath.Join(dir, "build-unknown.yaml")

	text = strings.Replace(string(raw),
		"    prepare: scripts/prepare-esp-image.sh",
		"    prepare: scripts/prepare-esp-image.sh\n    unknown_option: true", 1)
	if err := os.WriteFile(buildCfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(quietFlag, configFlag, buildCfg, commandCluster, commandList)
	if err != nil || !strings.Contains(stdout, "k8labs") {
		t.Fatalf("unknown build option stdout=%q err=%v", stdout, err)
	}

	boolCfg := filepath.Join(dir, "bad-bool.yaml")

	text = strings.Replace(string(raw), "  auto_prune: true", "  auto_prune: yes", 1)
	if err := os.WriteFile(boolCfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err = executeCompatCLI(quietFlag, configFlag, boolCfg, commandCluster, commandList)
	requireErrorText(t, err, "configuration error: invalid "+boolCfg)
}
