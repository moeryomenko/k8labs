package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/spf13/cobra"
)

const compatLockTemplate = `schema_version: 2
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
artifacts:
  - id: %s
    cache_path: %s
    sha256: "%s"
    url: "https://example.invalid/a"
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

func compatLockYAML(id, cachePath string, data []byte) []byte {
	sum := sha256.Sum256(data)
	return []byte(fmt.Sprintf(compatLockTemplate, id, cachePath, hex.EncodeToString(sum[:])))
}

const (
	snapshotEtcdFile     = "etcd.db"
	snapshotKindFile     = "kind.yaml"
	snapshotCAPIFile     = "capi.json"
	snapshotJournal      = "journal.json"
	snapshotMetadata     = "metadata.json"
	snapshotIDOne        = "2026-10-15T12-00-00Z"
	snapshotIDMissing    = "2026-10-16T00-00-00Z"
	snapshotNodeName     = "node"
	cachePopulateCommand = "populate"
	clusterFlag          = "--cluster"
)

func executeCompatCLI(args ...string) (stdoutResult, stderrResult string, resultErr error) {
	var stdout, stderr bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs(args)
	err := root.Execute()

	return stdout.String(), stderr.String(), err
}

func compatRepoRoot(t *testing.T) string {
	t.Helper()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func compatBaseConfig(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(compatRepoRoot(t), "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func writeCompatConfig(t *testing.T, dir, name, content string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func writeCompatFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeCompatPublishedSnapshot(t *testing.T, store, cluster, id string, createdAt uint64) string {
	t.Helper()

	dir := filepath.Join(store, cluster, "snapshots", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	journal := fmt.Sprintf(
		`{"schema_version":1,"snapshot":%q,"cluster":%q,"pid":1,"started_at":%d,"updated_at":%d,"phase":"complete","last_completed":"completed","current":"completed","steps":{"completed":%d},"error":null}`,
		id,
		cluster,
		createdAt,
		createdAt+1,
		createdAt+1,
	)
	files := []struct{ name, data string }{
		{snapshotEtcdFile, "example"},
		{snapshotKindFile, "kind: Cluster\n"},
		{snapshotCAPIFile, "{}"},
		{snapshotJournal, journal},
	}

	type record struct {
		Name string `json:"name"`
		Size int    `json:"size"`
		SHA  string `json:"sha256"`
	}

	records := make([]record, 0, len(files))
	kindDigest := ""

	for _, file := range files {
		content := []byte(file.data)
		if err := os.WriteFile(filepath.Join(dir, file.name), content, 0o600); err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(content)

		encoded := hex.EncodeToString(sum[:])
		if file.name == snapshotKindFile {
			kindDigest = encoded
		}

		records = append(records, record{file.name, len(content), encoded})
	}

	metadata := map[string]any{
		"schema_version": 2,
		"id":             id,
		"cluster":        cluster,
		"kind_cluster":   labLabel,
		"created_at":     createdAt,
		"status":         statusComplete,
		"tool_version":   "test",
		"paths": map[string]string{
			etcdLabel:     snapshotEtcdFile,
			"kind_config": snapshotKindFile,
			"capi_state":  snapshotCAPIFile,
			"journal":     snapshotJournal,
		},
		etcdLabel: map[string]any{
			"file":           snapshotEtcdFile,
			"member":         "m",
			"peer_url":       "p",
			"endpoint":       "e",
			"revision":       1,
			"keys":           1,
			"size":           7,
			"server_version": "v",
		},
		fieldKind: map[string]any{
			"name":           labLabel,
			snapshotNodeName: snapshotNodeName,
			"config_file":    snapshotKindFile,
			"config_sha256":  kindDigest,
		},
		"restore_path": etcdLabel,
		"files":        records,
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, snapshotMetadata), encoded, 0o600); err != nil {
		t.Fatal(err)
	}

	return dir
}

func compatTreeState(t *testing.T, root string) []string {
	t.Helper()

	var state []string

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		state = append(state, fmt.Sprintf("%s:%s:%d:%d", rel, info.Mode(), info.Size(), info.ModTime().UnixNano()))

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sort.Strings(state)

	return state
}
