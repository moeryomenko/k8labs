package main

const (
	etcdLabel    = "etcd"
	etcdDbFile   = "etcd.db"
	kindLabel    = "kind"
	kindYAMLFile = "kind.yaml"
)

const (
	fixtureCaseCount       = 188
	snapshotFixtureCluster = "k8labs"
	snapshotFixtureIDOne   = "2100-01-01T00-00-00Z"
	snapshotFixtureIDTwo   = "2100-01-02T00-00-00Z"
	snapshotFixtureUnixOne = uint64(4102444800)
	snapshotFixtureUnixTwo = uint64(4102531200)
	snapshotCAPIFile       = "capi.json"
	snapshotJournalFile    = "journal.json"
	nodeLabel              = "node"
	commandStatus          = "status"
	variantMissingMetadata = "missing-metadata"
	presentLabel           = "present"
)

const (
	keyCluster       = "cluster"
	keyCompleted     = "completed"
	keyCAPIState     = "capi_state"
	keyFile          = "file"
	keyLastCompleted = "last_completed"
	keyMachine       = "machine"
	keyPaths         = "paths"
	keySchemaVersion = "schema_version"
	keySHA256        = "sha256"
	keySize          = "size"
	kindPKIArchive   = "kind-pki.tar.zst"
)

const cacheLockTemplate = `schema_version: 2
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
    reference: "kindest/node:v1.37.0@sha256:%s"
    platform: linux/amd64
artifacts:
  - id: fixture-artifact
    cache_path: manifests/fixture.bin
    sha256: "%s"
    url: "https://example.invalid/fixture.bin"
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
