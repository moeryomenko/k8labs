//go:build linux

package hostcli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cache"
)

const preflightEmptyLock = `schema_version: 2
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

type preflightFixture struct {
	home, dir, config, agentRoot, cacheRoot string
}

func newPreflightFixture(t *testing.T) preflightFixture {
	t.Helper()

	home := t.TempDir()
	dir := t.TempDir()
	t.Setenv("HOME", home)

	fixture := preflightFixture{
		home:      home,
		dir:       dir,
		config:    filepath.Join(dir, "k8labs.yaml"),
		agentRoot: filepath.Join(home, ".config", "k8labs", "host-agent"),
		cacheRoot: filepath.Join(home, ".cache", "k8labs"),
	}

	lockPath, err := filepath.Abs("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	writePreflightFile(t, fixture.config, preflightConfigText(t, lockPath, "", ""))

	return fixture
}

func preflightConfigText(t *testing.T, lockPath, cacheRoot, agentDir string) string {
	t.Helper()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	source, err := os.ReadFile(filepath.Join(repoRoot, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	body := strings.Replace(
		string(source),
		"lock_file: versions.lock.yaml",
		"lock_file: "+lockPath,
		1,
	)
	body = strings.Replace(
		body,
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(repoRoot, "capi", "cluster.yaml"),
		1,
	)

	if cacheRoot != "" {
		body = strings.Replace(body, "cache_root: ~/.cache/k8labs", "cache_root: "+cacheRoot, 1)
	}

	if agentDir != "" {
		body = strings.Replace(
			body,
			"agent_config_dir: ~/.config/k8labs/host-agent",
			"agent_config_dir: "+agentDir,
			1,
		)
	}

	return body
}

func writePreflightFile(t *testing.T, path, body string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writePreflightSettings(t *testing.T, root, unit string) {
	t.Helper()

	body, err := json.Marshal(map[string]string{
		"agent_address":    "10.0.0.1",
		"server_name":      "hypervisor-agent",
		"manager_identity": "spiffe://k8labs/provider/manager",
		"unit":             unit,
		"tls_dir":          "/tls",
		"ssh_public_key":   "/key",
	})
	if err != nil {
		t.Fatal(err)
	}

	writePreflightFile(t, filepath.Join(root, "settings.json"), string(body))
}

func preflightTree(t *testing.T, roots ...string) []string {
	t.Helper()

	entries := []string{}

	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}

				return err
			}

			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}

			if entry.IsDir() {
				entries = append(entries, root+"|"+rel+"|dir")
				return nil
			}

			info, infoErr := entry.Info()
			if infoErr != nil {
				return infoErr
			}

			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}

			sum := sha256.Sum256(data)
			entries = append(
				entries,
				fmt.Sprintf("%s|%s|%o|%d|%x", root, rel, info.Mode().Perm(), info.Size(), sum),
			)

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	return entries
}

func populatePreflightCache(t *testing.T, root, lockPath string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}

	mirror := t.TempDir()
	if _, err := cache.PopulateFromDir(root, mirror, []byte(preflightEmptyLock)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(lockPath); err != nil {
		t.Fatal(err)
	}
}

func TestPreflightNetworkMutationsValidateConfigBeforeGate(t *testing.T) {
	fixture := newPreflightFixture(t)
	probes := &fakeProbes{}

	invalid := filepath.Join(fixture.dir, "invalid.yaml")
	writePreflightFile(t, invalid, preflightConfigText(t, "/nonexistent/lock.yaml", "", ""))

	body, err := os.ReadFile(invalid)
	if err != nil {
		t.Fatal(err)
	}

	writePreflightFile(
		t,
		invalid,
		strings.Replace(string(body), "schema_version: 1", "schema_version: 42", 1),
	)

	before := preflightTree(t, fixture.home, fixture.dir)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{commandSetup}, networkSetupGated},
		{[]string{commandSetup, forceFlagName}, networkSetupGated},
		{[]string{commandTeardown}, networkTeardownGated},
		{[]string{commandTeardown, forceFlagName}, networkTeardownGated},
	} {
		args := append([]string{configFlagName, fixture.config, networkCommand}, tc.args...)

		out, err := execute(t, probes, args...)
		if err == nil || err.Error() != tc.want ||
			!strings.HasSuffix(out, networkSelectedHumanFragment) || strings.Count(out, "\n") != 1 {
			t.Fatalf("args=%v out=%q err=%v", args, out, err)
		}
	}

	out, err := execute(t, probes, configFlagName, invalid, networkCommand, commandSetup)
	if err == nil || !strings.Contains(err.Error(), "configuration error: invalid") ||
		strings.Contains(err.Error(), "not yet supported") || out != "" {
		t.Fatalf("invalid config out=%q err=%v", out, err)
	}

	out, err = execute(
		t,
		probes,
		configFlagName,
		fixture.config,
		clusterFlagName,
		"missing",
		networkCommand,
		commandTeardown,
	)
	if err == nil || !strings.Contains(err.Error(), "unknown cluster") || out != "" {
		t.Fatalf("unknown cluster out=%q err=%v", out, err)
	}

	if probes.calls != 0 {
		t.Fatalf("preflight invoked %d probes", probes.calls)
	}

	if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
		t.Fatalf("network mutation preflight wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestPreflightAgentInstallVerifiesCacheReadOnly(t *testing.T) {
	t.Run("missing cache", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		probes := &fakeProbes{}
		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, probes, configFlagName, fixture.config, commandAgent, commandInstall)
		if err == nil ||
			!strings.Contains(err.Error(), "agent error: verified management cache required: cache directory is missing:") ||
			!strings.Contains(err.Error(), fixture.cacheRoot) ||
			out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if _, statErr := os.Stat(fixture.cacheRoot); !os.IsNotExist(statErr) {
			t.Fatalf("cache root created: %v", statErr)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("missing-cache preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("invalid cache generation", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		probes := &fakeProbes{}

		raw, err := os.ReadFile(filepath.Join("..", "..", "versions.lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}

		inventory, err := cache.ReadInventory(raw)
		if err != nil {
			t.Fatal(err)
		}

		if err = os.MkdirAll(inventory.Directory(fixture.cacheRoot), 0o700); err != nil {
			t.Fatal(err)
		}

		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, probes, configFlagName, fixture.config, commandAgent, commandInstall)
		if err == nil || !strings.Contains(err.Error(), "agent error: verified management cache required:") ||
			!strings.Contains(err.Error(), "missing cache metadata: lock.json") || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("invalid-cache preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("missing lock", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		missing := filepath.Join(fixture.dir, "missing.lock.yaml")
		config := filepath.Join(fixture.dir, "missing-lock.yaml")
		writePreflightFile(t, config, preflightConfigText(t, missing, "", ""))

		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandInstall)
		if err == nil || err.Error() != "lock file error: failed to read "+missing || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("missing-lock preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("invalid lock", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		lockPath := filepath.Join(fixture.dir, "bad.lock.yaml")
		writePreflightFile(t, lockPath, "schema_version: 1\n")

		config := filepath.Join(fixture.dir, "bad-lock.yaml")
		writePreflightFile(t, config, preflightConfigText(t, lockPath, "", ""))

		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandInstall)
		if err == nil || !strings.HasPrefix(err.Error(), "lock file error: invalid "+lockPath) || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("invalid-lock preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("valid cache still gated", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		probes := &fakeProbes{}
		lockPath := filepath.Join(fixture.dir, "empty.lock.yaml")
		writePreflightFile(t, lockPath, preflightEmptyLock)
		populatePreflightCache(t, fixture.cacheRoot, lockPath)
		config := filepath.Join(fixture.dir, "valid-cache.yaml")
		writePreflightFile(t, config, preflightConfigText(t, lockPath, "", ""))

		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, probes, configFlagName, config, commandAgent, commandInstall)
		if err == nil || err.Error() != "agent error: agent install is not yet supported" || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if probes.calls != 0 {
			t.Fatalf("preflight invoked %d probes", probes.calls)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("valid-cache preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("management cache root override", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		lockPath := filepath.Join(fixture.dir, "empty.lock.yaml")
		writePreflightFile(t, lockPath, preflightEmptyLock)
		populatePreflightCache(t, fixture.cacheRoot, lockPath)

		body := preflightConfigText(t, lockPath, filepath.Join(fixture.home, "missing-cache"), "")
		body = strings.Replace(
			body,
			"  name: k8labs-mgmt\n",
			"  name: k8labs-mgmt\n  cache_root: "+fixture.cacheRoot+"\n",
			1,
		)
		config := filepath.Join(fixture.dir, "management-cache.yaml")
		writePreflightFile(t, config, body)

		out, err := execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandInstall)
		if err == nil || err.Error() != "agent error: agent install is not yet supported" || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})
}

func TestPreflightAgentStartChecksSettingsAndQuadlet(t *testing.T) {
	t.Run("missing settings", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		probes := &fakeProbes{}
		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, probes, configFlagName, fixture.config, commandAgent, commandStart)

		want := "agent error: HostAgent settings are missing: " +
			filepath.Join(fixture.agentRoot, "settings.json") + "; run `k8labs agent install` first"
		if err == nil || err.Error() != want || out != "" {
			t.Fatalf("out=%q err=%v want=%q", out, err, want)
		}

		if probes.calls != 0 {
			t.Fatalf("preflight invoked %d probes", probes.calls)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("missing-settings preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("invalid settings", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		writePreflightFile(t, filepath.Join(fixture.agentRoot, "settings.json"), "{")

		out, err := execute(t, &fakeProbes{}, configFlagName, fixture.config, commandAgent, commandStart)
		if err == nil || !strings.HasPrefix(err.Error(), "agent error: invalid HostAgent settings:") || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		writePreflightFile(t, filepath.Join(fixture.agentRoot, "settings.json"), "{}")

		out, err = execute(t, &fakeProbes{}, configFlagName, fixture.config, commandAgent, commandStart)
		if err == nil || err.Error() != "agent error: invalid HostAgent settings" || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})

	t.Run("unit not regular file", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		unit := filepath.Join(fixture.dir, "agent.container")
		writePreflightSettings(t, fixture.agentRoot, unit)

		out, err := execute(t, &fakeProbes{}, configFlagName, fixture.config, commandAgent, commandStart)

		want := "agent error: HostAgent Quadlet is not a regular file: " +
			unit + "; run `k8labs agent install` first"
		if err == nil || err.Error() != want || out != "" {
			t.Fatalf("missing unit out=%q err=%v want=%q", out, err, want)
		}

		if err = os.Mkdir(unit, 0o700); err != nil {
			t.Fatal(err)
		}

		out, err = execute(t, &fakeProbes{}, configFlagName, fixture.config, commandAgent, commandStart)
		if err == nil || err.Error() != want || out != "" {
			t.Fatalf("directory unit out=%q err=%v want=%q", out, err, want)
		}
	})

	t.Run("valid installation still gated", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		probes := &fakeProbes{}
		unit := filepath.Join(fixture.dir, "agent.container")
		writePreflightFile(t, unit, "[Unit]\n")
		writePreflightSettings(t, fixture.agentRoot, unit)
		before := preflightTree(t, fixture.home, fixture.dir)

		out, err := execute(t, probes, configFlagName, fixture.config, commandAgent, commandStart)
		if err == nil || err.Error() != "agent error: agent start is not yet supported" || out != "" {
			t.Fatalf("out=%q err=%v", out, err)
		}

		if probes.calls != 0 {
			t.Fatalf("preflight invoked %d probes", probes.calls)
		}

		if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
			t.Fatalf("start preflight wrote files:\nbefore=%v\nafter=%v", before, after)
		}
	})

	t.Run("relative agent root", func(t *testing.T) {
		fixture := newPreflightFixture(t)
		config := filepath.Join(fixture.dir, "relative.yaml")

		lockPath, err := filepath.Abs("../../versions.lock.yaml")
		if err != nil {
			t.Fatal(err)
		}

		writePreflightFile(t, config, preflightConfigText(t, lockPath, "", "relative-agent"))
		t.Chdir(fixture.dir)

		out, err := execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandStart)

		want := "agent error: HostAgent settings are missing: " +
			filepath.Join(fixture.dir, "relative-agent", "settings.json") +
			"; run `k8labs agent install` first"
		if err == nil || err.Error() != want || out != "" {
			t.Fatalf("out=%q err=%v want=%q", out, err, want)
		}
	})

	t.Run("reinstall checks cache before settings", func(t *testing.T) {
		fixture := newPreflightFixture(t)

		out, err := execute(t, &fakeProbes{}, configFlagName, fixture.config, commandAgent, commandStart, "--reinstall")
		if err == nil || !strings.Contains(err.Error(), "agent error: verified management cache required:") || out != "" {
			t.Fatalf("missing cache out=%q err=%v", out, err)
		}

		lockPath := filepath.Join(fixture.dir, "empty.lock.yaml")
		writePreflightFile(t, lockPath, preflightEmptyLock)
		populatePreflightCache(t, fixture.cacheRoot, lockPath)
		config := filepath.Join(fixture.dir, "reinstall.yaml")
		writePreflightFile(t, config, preflightConfigText(t, lockPath, "", ""))

		out, err = execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandStart, "--reinstall")

		want := "agent error: HostAgent settings are missing: " +
			filepath.Join(fixture.agentRoot, "settings.json") + "; run `k8labs agent install` first"
		if err == nil || err.Error() != want || out != "" {
			t.Fatalf("valid cache out=%q err=%v want=%q", out, err, want)
		}

		unit := filepath.Join(fixture.dir, "agent.container")
		writePreflightFile(t, unit, "[Unit]\n")
		writePreflightSettings(t, fixture.agentRoot, unit)

		out, err = execute(t, &fakeProbes{}, configFlagName, config, commandAgent, commandStart, "--reinstall")
		if err == nil || err.Error() != "agent error: agent start is not yet supported" || out != "" {
			t.Fatalf("ready reinstall out=%q err=%v", out, err)
		}
	})
}

func TestResolveHostPathRejectsTildeWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")

	if _, err := resolveHostPath("~/.config/k8labs", "/work"); err == nil ||
		!strings.Contains(err.Error(), "HOME is not set") {
		t.Fatalf("err=%v", err)
	}

	got, err := resolveHostPath("relative/path", "/work")
	if err != nil || got != "/work/relative/path" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}
