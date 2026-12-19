package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	legacyClusterName       = "k8labs"
	legacyNullScalar        = "null"
	legacyKubernetesVersion = "v1.37.0"
)

const legacyValidConfig = `schema_version: 1
default_cluster: k8labs
global:
  cache_root: /var/cache/k8labs
clusters:
  k8labs:
    manifest: capi/cluster.yaml
    kubeconfig: build/kubeconfig
    kubernetes_version: v1.37.0
    network:
      bridge_name: k8sbr0
      cidr: 192.168.124.0/24
      gateway: 192.168.124.1
      dns: 192.168.124.1
      nat_table: k8slab
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 1
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
`

const legacyMinimalConfig = `schema_version: 1
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
default_cluster: k8labs
`

func legacyRootConfig(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("..", "..", "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func TestLegacyValidConfigParses(t *testing.T) {
	config, err := Parse([]byte(legacyValidConfig))
	if err != nil {
		t.Fatal(err)
	}

	if config.SchemaVersion != 1 || config.DefaultCluster != legacyClusterName {
		t.Fatalf("schema/default = %d/%q", config.SchemaVersion, config.DefaultCluster)
	}

	if config.Global.CacheRoot != "/var/cache/k8labs" {
		t.Fatalf("cache root = %q", config.Global.CacheRoot)
	}

	cluster := config.Clusters[legacyClusterName]
	if cluster.KubernetesVersion != legacyKubernetesVersion || cluster.Network.BridgeName != "k8sbr0" ||
		cluster.Network.Gateway != "192.168.124.1" || len(cluster.Workers) != 1 ||
		cluster.Workers[0].Machine.RAM != 4096 {
		t.Fatalf("cluster = %+v", cluster)
	}
}

func TestLegacyFieldDefaultsApply(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("K8LABS_CACHE_ROOT", "")

	config, err := Parse([]byte(legacyMinimalConfig))
	if err != nil {
		t.Fatal(err)
	}

	if config.Management.Name != "k8labs-mgmt" || config.Management.KindConfig != "kind.yaml" ||
		config.Management.LockFile != "versions.lock.yaml" ||
		config.Management.ProviderNamespace != "hypervisor-system" {
		t.Fatalf("management defaults = %+v", config.Management)
	}

	if config.Global.Tools.Kind != "kind" || config.Global.Timeouts.Default != 600 ||
		config.Global.Timeouts.ClusterReady != 1800 || config.Global.Concurrency.Downloads != 4 ||
		config.Global.Concurrency.ClusterOperations != 1 {
		t.Fatalf("global defaults = %+v", config.Global)
	}

	if config.Global.BaseImage != "build/k8labs-base.qcow2" || config.Global.Firmware != "build/CLOUDHV.fd" ||
		!strings.HasPrefix(config.Global.SnapshotDir, "~") {
		t.Fatalf("path defaults = %+v", config.Global)
	}

	cluster := config.Clusters[legacyClusterName]
	if cluster.Namespace != "default" || cluster.Manifest != "capi/cluster.yaml" ||
		cluster.Network.CIDR != "192.168.124.0/24" || cluster.Network.NATTable != "k8slab" ||
		cluster.Retention.Keep != 3 || cluster.Retention.StagingRetentionDays != 7 ||
		len(cluster.Workers) != 0 {
		t.Fatalf("cluster defaults = %+v", cluster)
	}
}

func TestLegacyInvalidSchemaVersionRejected(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(legacyMinimalConfig, "schema_version: 1", "schema_version: 99", 1)))
	if err == nil || !strings.Contains(err.Error(), "schema_version 99") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyMissingSchemaVersionRejected(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(legacyMinimalConfig, "schema_version: 1\n", "", 1)))
	if err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyMissingDefaultClusterRejected(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(legacyValidConfig, "default_cluster: k8labs\n", "", 1)))
	if err == nil || !strings.Contains(err.Error(), "default_cluster is required") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyDefaultClusterMustExist(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(legacyValidConfig, "default_cluster: k8labs", "default_cluster: nope", 1)))
	if err == nil || !strings.Contains(err.Error(), "not defined under clusters") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyUnknownTopLevelKeyRejected(t *testing.T) {
	_, err := Parse([]byte(legacyValidConfig + "\nclusterz: {}\n"))
	if err == nil || !strings.Contains(err.Error(), "clusterz") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyGatewayOutsideCIDRRejected(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(legacyValidConfig, "gateway: 192.168.124.1", "gateway: 10.9.9.1", 1)))
	if err == nil || !strings.Contains(err.Error(), "is outside") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyPublicCIDRRejected(t *testing.T) {
	text := strings.Replace(legacyValidConfig, "cidr: 192.168.124.0/24", "cidr: 8.8.8.0/24", 1)
	text = strings.Replace(text, "gateway: 192.168.124.1", "gateway: 8.8.8.1", 1)
	text = strings.Replace(text, "dns: 192.168.124.1", "dns: 8.8.8.1", 1)

	_, err := Parse([]byte(text))
	if err == nil || !strings.Contains(err.Error(), "private IPv4") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyInvalidClusterNameRejected(t *testing.T) {
	text := strings.Replace(legacyValidConfig, "  k8labs:\n", "  K8Labs:\n", 1)
	text = strings.Replace(text, "default_cluster: k8labs", "default_cluster: K8Labs", 1)

	_, err := Parse([]byte(text))
	if err == nil || !strings.Contains(err.Error(), "lower-case") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyZeroConcurrencyRejected(t *testing.T) {
	_, err := Parse([]byte(legacyMinimalConfig + "global:\n  concurrency:\n    downloads: 0\n"))
	if err == nil || !strings.Contains(err.Error(), "global.concurrency.downloads") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyDuplicateWorkerNameRejected(t *testing.T) {
	text := legacyValidConfig + "      - name: md-0\n        class: custom-worker\n        replicas: 1\n        machine:\n          cpu: 2\n          ram: 4096\n          disk: 40960\n"

	_, err := Parse([]byte(text))
	if err == nil || !strings.Contains(err.Error(), "duplicate name") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyShippedExampleIsValid(t *testing.T) {
	config, err := Parse([]byte(legacyRootConfig(t)))
	if err != nil {
		t.Fatal(err)
	}

	if config.DefaultCluster != legacyClusterName || config.SchemaVersion != 1 ||
		config.Management.Name != "k8labs-mgmt" || len(config.Clusters[legacyClusterName].Workers) != 2 {
		t.Fatalf("example config = %+v", config)
	}

	if got := strings.Join(sortedConfigClusterNames(config.Clusters), ","); got != legacyClusterName {
		t.Fatalf("cluster names = %q", got)
	}
}

func TestLegacyCIDRInputValidation(t *testing.T) {
	for _, cidr := range []string{"192.168.0.0/33", "192.168.0.0", "not-a-cidr/24"} {
		text := strings.Replace(legacyValidConfig, "cidr: 192.168.124.0/24", "cidr: "+cidr, 1)
		if _, err := Parse([]byte(text)); err == nil {
			t.Fatalf("invalid CIDR %q accepted", cidr)
		}
	}

	valid := strings.Replace(legacyValidConfig, "cidr: 192.168.124.0/24", "cidr: 10.0.0.0/8", 1)
	valid = strings.Replace(valid, "gateway: 192.168.124.1", "gateway: 10.0.0.1", 1)

	valid = strings.Replace(valid, "dns: 192.168.124.1", "dns: 10.0.0.1", 1)
	if _, err := Parse([]byte(valid)); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyExpandPathTilde(t *testing.T) {
	if got := ExpandPath("~/.cache/k8labs", "/work", "/home/lab"); got != "/home/lab/.cache/k8labs" {
		t.Fatalf("expanded = %q", got)
	}

	if got := ExpandPath("build/k8labs-base.qcow2", "/work", "/home/lab"); got != "/work/build/k8labs-base.qcow2" {
		t.Fatalf("relative = %q", got)
	}
}

func TestLegacyLoadReportsMissingAndInvalidPaths(t *testing.T) {
	_, _, err := Discover("/nonexistent/k8labs.yaml", ".")
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/k8labs.yaml") {
		t.Fatalf("missing error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "k8labs.yaml")

	invalid := strings.Replace(legacyMinimalConfig, "schema_version: 1", "schema_version: 7", 1)
	if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err = Discover(path, ".")
	if err == nil || !strings.Contains(err.Error(), "k8labs.yaml") ||
		!strings.Contains(err.Error(), "schema_version 7") {
		t.Fatalf("invalid error = %v", err)
	}
}

func TestLegacyDiscoverWalksUpwards(t *testing.T) {
	dir := t.TempDir()

	nested := filepath.Join(dir, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "k8labs.yaml")
	if err := os.WriteFile(path, []byte(legacyMinimalConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	_, got, err := Discover("", nested)
	if err != nil || got != path {
		t.Fatalf("discover = %q, %v", got, err)
	}
}

func TestConfigNullScalarAndBooleanParity(t *testing.T) {
	text := strings.Replace(legacyValidConfig, "    manifest: capi/cluster.yaml", "    manifest: null", 1)
	text = strings.Replace(text, "    kubernetes_version: v1.37.0", "    kubernetes_version: null", 1)

	config, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}

	cluster := config.Clusters[legacyClusterName]
	if cluster.Manifest != legacyNullScalar || cluster.KubernetesVersion != legacyNullScalar {
		t.Fatalf("null scalars = %q/%q", cluster.Manifest, cluster.KubernetesVersion)
	}

	for _, value := range []string{legacyNullScalar, "~", "", "yes", "no", "on", "off", "tRue"} {
		mutated := legacyMinimalConfig + "snapshots:\n  auto_prune: " + value + "\n"
		if _, err := Parse([]byte(mutated)); err == nil {
			t.Fatalf("invalid bool %q accepted", value)
		}
	}

	for _, value := range []string{"true", "True", "TRUE", "false", "False", "FALSE"} {
		mutated := legacyMinimalConfig + "snapshots:\n  auto_prune: " + value + "\n"
		if _, err := Parse([]byte(mutated)); err != nil {
			t.Fatalf("valid bool %q rejected: %v", value, err)
		}
	}

	for _, section := range []string{"global: null", "snapshots: null", "clusters: null", "management: null"} {
		if _, err := Parse([]byte(legacyMinimalConfig + section + "\n")); err == nil {
			t.Fatalf("null block %q accepted", section)
		}
	}
}

func TestConfigNumericScalarLexemesMatchLegacy(t *testing.T) {
	for _, value := range []string{"07", "1_0", "-0", "-1", "0X2", "4294967296"} {
		text := strings.Replace(legacyMinimalConfig, "schema_version: 1", "schema_version: "+value, 1)
		if _, err := Parse([]byte(text)); err == nil {
			t.Fatalf("invalid schema_version %q accepted", value)
		}
	}

	for _, value := range []string{"0x2", "0o2", "0b10"} {
		text := strings.Replace(legacyMinimalConfig, "schema_version: 1", "schema_version: "+value, 1)

		_, err := Parse([]byte(text))
		if err == nil || !strings.Contains(err.Error(), "schema_version 2") {
			t.Fatalf("schema_version %q error = %v", value, err)
		}
	}
}

func TestConfigExplicitTagsAnchorsAndByteOrderMark(t *testing.T) {
	tagged := strings.Replace(legacyValidConfig, "schema_version: 1", "schema_version: !!str 1", 1)
	tagged = strings.Replace(tagged, "    kubernetes_version: v1.37.0", "    kubernetes_version: !!float v1.37.0", 1)
	tagged = strings.Replace(tagged, "  k8labs:\n", "  k8labs:\n    namespace: !!int 5\n", 1)

	config, err := Parse([]byte(tagged))
	if err != nil {
		t.Fatal(err)
	}

	if config.Clusters["k8labs"].Namespace != "5" ||
		config.Clusters["k8labs"].KubernetesVersion != legacyKubernetesVersion {
		t.Fatalf("tagged scalar values = %+v", config.Clusters["k8labs"])
	}

	quoted := strings.Replace(legacyValidConfig, "schema_version: 1", `schema_version: !!str "1"`, 1)
	if _, err := Parse([]byte(quoted)); err == nil {
		t.Fatal("quoted explicit-tag integer accepted")
	}

	anchored := `schema_version: 1
default_cluster: c
clusters:
  c:
    kubernetes_version: &v v1.37.0
    control_plane: &cp
      cpu: 2
      ram: 2048
      disk: 20480
  d:
    kubernetes_version: *v
    control_plane: *cp
`

	config, err = Parse([]byte(anchored))
	if err != nil {
		t.Fatal(err)
	}

	if config.Clusters["c"].KubernetesVersion != legacyKubernetesVersion ||
		config.Clusters["d"].ControlPlane.CPU != 2 {
		t.Fatalf("anchored clusters = %+v", config.Clusters)
	}

	if _, err := Parse(append([]byte{0xEF, 0xBB, 0xBF}, []byte(legacyValidConfig)...)); err == nil {
		t.Fatal("byte order mark accepted")
	}

	if _, err := Parse([]byte(legacyValidConfig + "---\n" + legacyMinimalConfig)); err == nil {
		t.Fatal("multiple documents accepted")
	}
}

func TestConfigRejectsMergeKeyAndAllowsUnknownBuildFields(t *testing.T) {
	merged := legacyMinimalConfig + "snapshots:\n  <<: {auto_prune: false}\n  auto_prune: true\n"
	if _, err := Parse([]byte(merged)); err == nil {
		t.Fatal("merge key accepted")
	}

	withBuild := legacyMinimalConfig + "global:\n  build:\n    unknown_option: true\n"

	config, err := Parse([]byte(withBuild))
	if err != nil {
		t.Fatal(err)
	}

	if config.Global.Build.BakeImage != "localhost/k8labs-bake:dev" {
		t.Fatalf("build defaults lost: %+v", config.Global.Build)
	}
}
