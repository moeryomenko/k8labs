package operational

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func repositoryRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "versions.lock.yaml")); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("cannot determine repository root")
		}

		dir = parent
	}
}

func readInput(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), path))
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestManagementKindInput(t *testing.T) {
	raw := readInput(t, "kind.yaml")

	var cfg struct {
		Name       string `yaml:"name"`
		Networking struct {
			DisableDefaultCNI bool `yaml:"disableDefaultCNI"`
		} `yaml:"networking"`
		Nodes []struct {
			Image                string `yaml:"image"`
			ExtraMounts          []any  `yaml:"extraMounts"`
			KubeadmConfigPatches []any  `yaml:"kubeadmConfigPatches"`
		} `yaml:"nodes"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.Name != "k8labs-mgmt" || cfg.Networking.DisableDefaultCNI || len(cfg.Nodes) == 0 {
		t.Fatalf("unexpected Kind management configuration: %+v", cfg)
	}

	if !strings.HasPrefix(cfg.Nodes[0].Image, "kindest/node:v1.37.0@sha256:") || len(cfg.Nodes[0].ExtraMounts) != 0 ||
		len(cfg.Nodes[0].KubeadmConfigPatches) != 0 {
		t.Fatal("unexpected Kind node configuration")
	}

	for _, forbidden := range []string{"/dev/kvm", "/run/user", "k8netd", "/host-state", "systemd"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("Kind config contains %s", forbidden)
		}
	}

	var lock struct {
		Kind struct {
			NodeImage string `yaml:"node_image"`
		} `yaml:"kind"`
	}
	if err := yaml.Unmarshal(readInput(t, "versions.lock.yaml"), &lock); err != nil {
		t.Fatal(err)
	}

	if cfg.Nodes[0].Image != lock.Kind.NodeImage {
		t.Fatal("Kind image differs from lock")
	}
}

func TestBakeContainerInputs(t *testing.T) {
	container := string(readInput(t, "bake/Containerfile"))
	for _, required := range []string{"ARG PACKER_PLUGIN_REF", `git fetch --depth 1 origin "${PACKER_PLUGIN_REF}"`, `test "$(git rev-parse HEAD)" = "${PACKER_PLUGIN_REF}"`, "ARG CH_VERSION="} {
		if !strings.Contains(container, required) {
			t.Fatalf("bake container missing %q", required)
		}
	}

	if strings.Contains(container, "git clone --depth 1 --branch") {
		t.Fatal("plugin fetch is not pinned to its commit")
	}

	verifyBakeImageDigests(t, container)

	var lock struct {
		CloudHypervisor struct {
			Version string `yaml:"version"`
		} `yaml:"cloud_hypervisor"`
		Packer struct {
			Version string `yaml:"version"`
		} `yaml:"packer"`
		Plugins struct {
			CloudHypervisor struct {
				Commit string `yaml:"commit"`
			} `yaml:"cloud_hypervisor"`
		} `yaml:"plugins"`
	}
	if err := yaml.Unmarshal(readInput(t, "versions.lock.yaml"), &lock); err != nil {
		t.Fatal(err)
	}

	if lock.CloudHypervisor.Version == "" || !strings.Contains(container, lock.CloudHypervisor.Version) {
		t.Fatal("Cloud Hypervisor version differs from lock")
	}

	packerVersion := strings.TrimPrefix(lock.Packer.Version, "v")
	if packerVersion == "" || !strings.Contains(container, "docker.io/hashicorp/packer:"+packerVersion) {
		t.Fatal("Packer version differs from lock")
	}

	commit := lock.Plugins.CloudHypervisor.Commit
	if commit == "" || !strings.Contains(container, "ARG PACKER_PLUGIN_REF="+commit) {
		t.Fatal("bake plugin commit differs from lock")
	}

	if _, err := os.Stat(filepath.Join(repositoryRoot(t), "Taskfile.yml")); !os.IsNotExist(err) {
		t.Fatal("root Taskfile exists or cannot be checked")
	}
}

func verifyBakeImageDigests(t *testing.T, container string) {
	t.Helper()

	for line := range strings.SplitSeq(container, "\n") {
		if strings.HasPrefix(line, "FROM ") && !strings.Contains(line, "@sha256:") {
			t.Fatalf("bake parent image is missing its digest in %q", line)
		}
	}

	if !strings.Contains(container, "ARG CH_SHA256=") || !strings.Contains(container, "| sha256sum --check") {
		t.Fatal("bake hypervisor download lacks a checksum gate")
	}
}
