package lockfile

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const operationalMinimalLock = `schema_version: 2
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
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: "kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
    platform: linux/amd64
artifacts:
  - id: cluster-api-v1.14.2-core-components
    cache_path: manifests/cluster-api-v1.14.2-core-components.yaml
    sha256: "b2fff42cb5e35440ed963a463c5ab128004481b5a4336ea0005812be2ff7e2a8"
    url: "https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/core-components.yaml"
guest_upgrade_artifacts:
  - id: kubelet-v1.37.0
    component: kubelet
    version: v1.37.0
    cache_path: guest/kubernetes/v1.37.0/kubelet-linux-amd64
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://dl.k8s.io/v1.37.0/bin/linux/amd64/kubelet"
  - id: kubernetes-control-plane-v1.37.0
    component: kubernetes-control-plane
    version: v1.37.0
    cache_path: guest/kubernetes/v1.37.0/kubernetes-server-linux-amd64.tar.gz
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://dl.k8s.io/v1.37.0/bin/linux/amd64/kubernetes-server.tar.gz"
  - id: cri-o-v1.37.0
    component: cri-o
    version: v1.37.0
    cache_path: guest/cri-o/v1.37.0/cri-o.amd64.tar.gz
    sha256: "ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044"
    url: "https://storage.googleapis.com/cri-o/artifacts/cri-o.amd64.tar.gz"
kubernetes_upgrade_matrix:
  - kubernetes: v1.37.0
    kubelet_artifact: kubelet-v1.37.0
    control_plane_artifact: kubernetes-control-plane-v1.37.0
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

func canonicalMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()

	canonical, err := Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	var document map[string]any
	if err := json.Unmarshal(canonical, &document); err != nil {
		t.Fatal(err)
	}

	return document
}

func TestLegacyRepositoryLockParses(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if err := Validate(raw); err != nil {
		t.Fatal(err)
	}

	lock := canonicalMap(t, raw)
	if lock["schema_version"] != float64(2) {
		t.Fatalf("schema = %v", lock["schema_version"])
	}

	kubernetes := lock["kubernetes"].(map[string]any)
	if kubernetes["version"] != "v1.37.0" || kubernetes["cri_o"] != "v1.37.0" {
		t.Fatalf("kubernetes = %v", kubernetes)
	}

	provider := lock["cluster_api_hypervisor"].(map[string]any)
	if provider["version"] != "v0.3.23" ||
		provider["commit"] != "9c4ba781c55671f3fcd16fac3b1e75a472a08562" {
		t.Fatalf("provider = %v", provider)
	}

	if len(lock["oci_images"].([]any)) != 3 || len(lock["artifacts"].([]any)) != 3 ||
		len(lock["guest_upgrade_artifacts"].([]any)) != 22 ||
		len(lock["kubernetes_upgrade_matrix"].([]any)) != 6 {
		t.Fatalf("lock counts changed")
	}

	kind := lock["kind"].(map[string]any)
	if kind["version"] != "v0.33.0" ||
		!strings.HasPrefix(kind["node_image"].(string), "kindest/node:v1.37.0@sha256:") {
		t.Fatalf("kind = %v", kind)
	}

	image := provider["image"].(map[string]any)
	if !strings.HasPrefix(image["reference"].(string), "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:") {
		t.Fatalf("provider image = %v", image)
	}

	seen := false

	for _, item := range lock["oci_images"].([]any) {
		if item.(map[string]any)["id"] == "grpcurl-proxy" {
			seen = true
		}
	}

	if !seen {
		t.Fatal("grpcurl-proxy image missing")
	}
}

func TestLegacyRepositoryArtifactLookupCoversBothGroups(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	lock := canonicalMap(t, raw)
	find := func(id string) map[string]any {
		for _, group := range []string{"artifacts", "guest_upgrade_artifacts"} {
			for _, item := range lock[group].([]any) {
				artifact := item.(map[string]any)
				if artifact["id"] == id {
					return artifact
				}
			}
		}

		return nil
	}

	cert := find("cert-manager-v1.21.2-manifest")
	if cert == nil || cert["cache_path"] != "manifests/cert-manager-v1.21.2.yaml" {
		t.Fatalf("cert-manager artifact = %v", cert)
	}

	crun := find("crun-1.29.1")
	if crun == nil || crun["component"] != "crun" {
		t.Fatalf("crun artifact = %v", crun)
	}

	if find("does-not-exist") != nil {
		t.Fatal("unknown artifact found")
	}
}

func TestLegacyMinimalLockParses(t *testing.T) {
	if err := Validate([]byte(operationalMinimalLock)); err != nil {
		t.Fatal(err)
	}

	lock := canonicalMap(t, []byte(operationalMinimalLock))
	if _, ok := lock["kernel_comparison"]; ok {
		t.Fatal("kernel comparison unexpectedly present")
	}

	if len(lock["artifacts"].([]any)) != 1 || len(lock["guest_upgrade_artifacts"].([]any)) != 3 {
		t.Fatal("minimal artifact counts changed")
	}

	images := lock["oci_images"].([]any)
	if len(images) != 1 || images[0].(map[string]any)["id"] != "kind-node" {
		t.Fatalf("oci images = %v", images)
	}
}

func TestLegacyCanonicalJSONMatchesPythonShape(t *testing.T) {
	canonical, err := Canonical([]byte(operationalMinimalLock))
	if err != nil {
		t.Fatal(err)
	}

	rendered := string(canonical)
	if !strings.HasSuffix(rendered, "}\n") {
		t.Fatalf("canonical ending = %q", rendered)
	}

	if strings.Contains(rendered, ": ") || strings.Contains(rendered, ", ") {
		t.Fatal("canonical JSON is not compact")
	}

	first, last := strings.Index(rendered, `"artifacts"`), strings.LastIndex(rendered, `"schema_version"`)
	if first < 0 || last < 0 || first >= last {
		t.Fatal("canonical keys are not sorted")
	}

	if !strings.Contains(rendered, `"schema_version":2`) {
		t.Fatal("canonical schema version missing")
	}
}

func TestLegacyInvalidSchemaVersionRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock, "schema_version: 2", "schema_version: 1", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "schema_version 1 is not supported; this build requires 2") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyMutableReferenceRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock,
		`reference: "kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"`,
		`reference: "kindest/node:latest"`, 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "sha256 digest") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyDuplicateArtifactIDRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock,
		"  - id: kubelet-v1.37.0\n    component: kubelet\n",
		"  - id: cluster-api-v1.14.2-core-components\n    component: kubelet\n", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "duplicate artifact id") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyAbsoluteCachePathRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock, "    cache_path: oci/kind-node", "    cache_path: /etc/passwd", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "stays inside the cache") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyParentCachePathRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock,
		"    cache_path: manifests/cluster-api-v1.14.2-core-components.yaml",
		"    cache_path: ../escape.yaml", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "stays inside the cache") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyHTTPURLRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock, "https://dl.k8s.io/v1.37.0", "http://dl.k8s.io/v1.37.0", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "must use HTTPS") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyBadCommitRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock,
		`commit: "9633fede2b0f6c5cec40a93f935e9ae823768a99"`, `commit: "main"`, 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "Git commit") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyDanglingMatrixReferenceRejected(t *testing.T) {
	raw := strings.Replace(operationalMinimalLock,
		"    kubelet_artifact: kubelet-v1.37.0",
		"    kubelet_artifact: kubelet-v0.0.0", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "must reference a locked artifact") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyMissingRequiredFieldRejected(t *testing.T) {
	kindBlock := `kind:
  version: v0.33.0
  node_image: "kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
`
	raw := strings.Replace(operationalMinimalLock, kindBlock, "", 1)

	err := Validate([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "missing field `kind`") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyCanonicalJSONRoundTripsValidatedDocument(t *testing.T) {
	if err := Validate([]byte(operationalMinimalLock)); err != nil {
		t.Fatal(err)
	}

	canonical, err := Canonical([]byte(operationalMinimalLock))
	if err != nil {
		t.Fatal(err)
	}

	if err := Validate(canonical); err != nil {
		t.Fatalf("canonical JSON rejected: %v", err)
	}

	again, err := Canonical(canonical)
	if err != nil || !bytes.Equal(again, canonical) {
		t.Fatalf("round trip mismatch: %v", err)
	}

	digest, err := Digest([]byte(operationalMinimalLock))
	if err != nil {
		t.Fatal(err)
	}

	canonicalDigest, err := Digest(canonical)
	if err != nil || canonicalDigest != digest {
		t.Fatalf("digests differ: %s vs %s (%v)", digest, canonicalDigest, err)
	}
}

func TestCanonicalYAMLSerializationParity(t *testing.T) {
	raw := operationalMinimalLock + `notes_float: 1.0
notes_exp: 1e2
notes_small: 1e-6
notes_large: 1e16
notes_string: 07
notes_merge:
  <<: {a: 1}
  b: 2
notes_inf: .inf
notes_yes: yes
notes_html: "<>&"
`

	canonical, err := Canonical([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}

	text := string(canonical)
	for _, want := range []string{
		`"notes_float":1.0`,
		`"notes_exp":100.0`,
		`"notes_small":1e-6`,
		`"notes_large":1e+16`,
		`"notes_string":"07"`,
		`"notes_merge":{"<<":{"a":1},"b":2}`,
		`"notes_inf":null`,
		`"notes_yes":"yes"`,
		`"notes_html":"<>&"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("canonical missing %s: %s", want, text)
		}
	}
}

func TestCanonicalRejectsDuplicateKeysAndMultipleDocuments(t *testing.T) {
	duplicate := operationalMinimalLock + "notes: 1\nnotes: 2\n"
	if _, err := Canonical([]byte(duplicate)); err == nil {
		t.Fatal("duplicate keys accepted")
	}

	multiple := operationalMinimalLock + "---\nnotes: 1\n"
	if _, err := Canonical([]byte(multiple)); err == nil {
		t.Fatal("multiple documents accepted")
	}
}

func TestCanonicalRejectsOutOfRangeIntegerLexemes(t *testing.T) {
	for _, value := range []string{
		"99999999999999999999999999",
		"-9223372036854775809",
		"18446744073709551616",
		"0x10000000000000000",
	} {
		if _, err := Canonical([]byte("notes: " + value + "\n")); err == nil {
			t.Fatalf("out-of-range integer %q accepted", value)
		}
	}

	canonical, err := Canonical([]byte("notes: 18446744073709551615\n"))
	if err != nil || !strings.Contains(string(canonical), `"notes":18446744073709551615`) {
		t.Fatalf("valid uint64 rejected: %s %v", canonical, err)
	}
}

func TestSchemaRejectsOptionalFieldTypes(t *testing.T) {
	for name, raw := range map[string]string{
		"platform integer": strings.Replace(operationalMinimalLock, "platform: linux/amd64", "platform: 5", 1),
		"images scalar":    operationalMinimalLock + "images: 5\n",
		"plugins repository": operationalMinimalLock +
			"plugins:\n  cloud_hypervisor:\n    repository: 5\n",
		"kernel rpm type": operationalMinimalLock +
			"kernel_comparison:\n  stock:\n    version: v\n    source: https://x\n    rpms:\n      - id: a\n        url: 0\n        sha256: bad\n  custom:\n    version: v\n    source_commit: c\n    source_describe: d\n    base_config: b\n    base_config_sha256: b\n    config_fragment: f\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := Validate([]byte(raw)); err == nil {
				t.Fatal("invalid schema accepted")
			}
		})
	}
}
