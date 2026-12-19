package validation

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/config"
)

func parityFixture(name string) string {
	return filepath.Join("testdata", "validation", name)
}

func parityRepoRoot(t *testing.T) string {
	t.Helper()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func parityShippedConfig(t *testing.T) config.Config {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(parityRepoRoot(t), "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

func parityConfigForManifest(t *testing.T, manifest string) config.Config {
	t.Helper()
	cfg := parityShippedConfig(t)
	cl := cfg.Clusters["k8labs"]
	cl.Manifest = manifest
	cfg.Clusters["k8labs"] = cl

	return cfg
}

func parityLock(t *testing.T) []byte {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(parityRepoRoot(t), "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func parityPinnedVersion(t *testing.T, lock []byte) string {
	t.Helper()

	var pinned struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err := yaml.Unmarshal(lock, &pinned); err != nil {
		t.Fatal(err)
	}

	return pinned.Kubernetes.Version
}

func parityAddonDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(parityRepoRoot(t), "capi", "addons")
}

func parityAddonFiles(t *testing.T) []string {
	t.Helper()
	dir := parityAddonDir(t)

	var files []string

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if entry.IsDir() {
			return nil
		}

		ext := filepath.Ext(entry.Name())
		if ext == ".yaml" || ext == ".yml" {
			files = append(files, path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sort.Strings(files)

	return files
}

func parityValidateManifestFiles(paths []string, addonDir, expected string) error {
	if _, err := ParseManifests(paths); err != nil {
		return err
	}

	if err := CheckSchemas(paths); err != nil {
		return err
	}

	if err := CheckReferences(paths); err != nil {
		return err
	}

	if err := CheckSelectedManifestTopology(paths, expected); err != nil {
		return err
	}

	return CheckAddons(paths, addonDir)
}

func parityRequireErrorContains(t *testing.T, err error, parts ...string) {
	t.Helper()

	if err == nil {
		t.Fatal("expected an error")
	}

	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}
}

func TestShippedClusterManifestValidatesCleanAlone(t *testing.T) {
	cluster := filepath.Join(parityRepoRoot(t), "capi", "cluster.yaml")

	objects, err := ParseManifests([]string{cluster})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 7 {
		t.Fatalf("got %d objects, want 7", len(objects))
	}

	if err := parityValidateManifestFiles([]string{cluster}, "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestShippedClusterManifestAndAddonsValidateClean(t *testing.T) {
	paths := append(
		[]string{filepath.Join(parityRepoRoot(t), "capi", "cluster.yaml")},
		parityAddonFiles(t)...,
	)
	if err := parityValidateManifestFiles(paths, parityAddonDir(t), ""); err != nil {
		t.Fatal(err)
	}
}

func TestShippedClusterManifestValidatesAgainstConfiguration(t *testing.T) {
	root := parityRepoRoot(t)
	cfg := parityShippedConfig(t)
	lock := parityLock(t)

	paths := append([]string{filepath.Join(root, "capi", "cluster.yaml")}, parityAddonFiles(t)...)
	if err := parityValidateManifestFiles(paths, parityAddonDir(t), "k8labs"); err != nil {
		t.Fatal(err)
	}

	cl := cfg.Clusters["k8labs"]
	if err := CheckTopology(paths, "k8labs", cl, lock); err != nil {
		t.Fatal(err)
	}

	if err := CheckTemplates(paths, "k8labs", cl, cfg.Global.BaseImage, lock); err != nil {
		t.Fatal(err)
	}

	objects, err := ParseManifests(paths)
	if err != nil {
		t.Fatal(err)
	}

	names := map[string]bool{}
	for _, object := range objects {
		names[object.Metadata.Name] = true
	}

	if !names["hypervisor-cluster-template"] || !names["k8labs"] {
		t.Fatalf("missing shipped object names: %v", names)
	}
}

func TestSecondClusterManifestValidatesAgainstItsConfiguration(t *testing.T) {
	root := parityRepoRoot(t)

	primaryRaw, err := os.ReadFile(filepath.Join(root, "capi", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	primary := string(primaryRaw)

	classEnd := strings.Index(primary, "\n---\n# HypervisorClusterTemplate")
	if classEnd < 0 {
		t.Fatal("ClusterClass boundary not found")
	}

	lab2Raw, err := os.ReadFile(filepath.Join(root, "capi", "cluster-lab2.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	combined := filepath.Join(t.TempDir(), "cluster-lab2-set.yaml")
	if err := os.WriteFile(combined, []byte(primary[:classEnd]+"\n---\n"+string(lab2Raw)), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := parityShippedConfig(t)
	cl := cfg.Clusters["k8labs"]
	cl.Manifest = combined
	cl.CAPIName = "k8labs-2"
	workers := make([]config.Worker, 0, 1)

	for _, worker := range cl.Workers {
		if worker.Name == "md-0" {
			worker.Replicas = 3
			workers = append(workers, worker)
		}
	}

	if len(workers) != 1 {
		t.Fatalf("expected md-0 worker, got %v", workers)
	}

	cl.Workers = workers
	cfg.Clusters["k8labs"] = cl
	lock := parityLock(t)

	refErr := CheckReferences([]string{combined})
	parityRequireErrorContains(t, refErr, "hypervisor-cluster", "not defined in this manifest set")

	if err := CheckSchemas([]string{combined}); err != nil {
		t.Fatal(err)
	}

	if err := CheckSelectedManifestTopology([]string{combined}, "k8labs-2"); err != nil {
		t.Fatal(err)
	}

	if err := CheckTopology([]string{combined}, "k8labs", cl, lock); err != nil {
		t.Fatal(err)
	}

	if err := CheckTemplates([]string{combined}, "k8labs", cl, cfg.Global.BaseImage, lock); err != nil {
		t.Fatal(err)
	}

	if pinned := parityPinnedVersion(t, lock); cl.KubernetesVersion != pinned {
		t.Fatalf("config pins %q, lock pins %q", cl.KubernetesVersion, pinned)
	}
}

func TestTopologyOnlyClusterManifestReportsMissingClusterClass(t *testing.T) {
	path := filepath.Join(parityRepoRoot(t), "capi", "cluster-lab2.yaml")
	if _, err := ParseManifests([]string{path}); err != nil {
		t.Fatal(err)
	}

	if err := CheckSchemas([]string{path}); err != nil {
		t.Fatal(err)
	}

	err := CheckManifestTopology([]string{path})
	parityRequireErrorContains(
		t,
		err,
		"hypervisor-cluster-template",
		"no ClusterClass is declared in this manifest set",
	)
}

func TestManifestMissingSpecIsRejected(t *testing.T) {
	err := CheckSchemas([]string{parityFixture("missing-spec.yaml")})
	parityRequireErrorContains(t, err, "spec is missing")
}

func TestDanglingTemplateReferenceIsRejected(t *testing.T) {
	path := parityFixture("dangling-template-ref.yaml")
	if err := CheckSchemas([]string{path}); err != nil {
		t.Fatal(err)
	}

	err := CheckReferences([]string{path})
	parityRequireErrorContains(
		t,
		err,
		"hypervisor-worker-machine-template-missing",
		"not defined in this manifest set",
	)
}

func TestTopologyVersionDriftIsRejectedAgainstConfiguration(t *testing.T) {
	path := parityFixture("version-drift.yaml")
	cfg := parityConfigForManifest(t, path)
	err := CheckTopology([]string{path}, "k8labs", cfg.Clusters["k8labs"], parityLock(t))
	parityRequireErrorContains(t, err, "v1.32.13", "v1.37.0", "kubernetes.version")
}

func TestTopologyVersionDriftIsRejectedByLockAlone(t *testing.T) {
	path := parityFixture("version-drift.yaml")
	cl := parityConfigForManifest(t, path).Clusters["k8labs"]
	cl.KubernetesVersion = "v1.32.13"
	err := CheckTopology([]string{path}, "k8labs", cl, parityLock(t))
	parityRequireErrorContains(t, err, "v1.32.13", "v1.37.0", "versions.lock.yaml")
}

func TestReplicaMismatchIsRejected(t *testing.T) {
	path := parityFixture("replica-mismatch.yaml")
	cfg := parityConfigForManifest(t, path)
	err := CheckTopology([]string{path}, "k8labs", cfg.Clusters["k8labs"], parityLock(t))
	parityRequireErrorContains(
		t,
		err,
		"MachineDeployment md-0",
		"3 replica(s)",
		"workers[md-0].replicas is 1",
	)
}

func TestImagePathMismatchIsRejected(t *testing.T) {
	path := parityFixture("image-mismatch.yaml")
	cfg := parityConfigForManifest(t, path)
	err := CheckTemplates(
		[]string{path},
		"k8labs",
		cfg.Clusters["k8labs"],
		cfg.Global.BaseImage,
		parityLock(t),
	)
	parityRequireErrorContains(t, err, "other-base.qcow2", "global.base_image")
}

func TestGatewayOutsideCIDRIsRejected(t *testing.T) {
	path := parityFixture("bad-network.yaml")
	cfg := parityConfigForManifest(t, path)
	err := CheckTemplates(
		[]string{path},
		"k8labs",
		cfg.Clusters["k8labs"],
		cfg.Global.BaseImage,
		parityLock(t),
	)
	parityRequireErrorContains(
		t,
		err,
		"192.168.125.1 is outside",
		"192.168.124.0/24",
		"clusters.k8labs.network.gateway is 192.168.124.1",
	)
}

func TestImageVersionDriftIsRejected(t *testing.T) {
	raw, err := os.ReadFile(parityFixture("cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	const (
		oldImage = "        - version: v1.37.0\n          path: /host-state/images/k8labs-base.qcow2"
		newImage = "        - version: v1.35.0\n          path: /host-state/images/k8labs-base.qcow2"
	)

	drifted := strings.Replace(string(raw), oldImage, newImage, 1)
	if drifted == string(raw) {
		t.Fatal("fixture image version not found")
	}

	path := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(path, []byte(drifted), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := parityConfigForManifest(t, path)
	err = CheckTemplates(
		[]string{path},
		"k8labs",
		cfg.Clusters["k8labs"],
		cfg.Global.BaseImage,
		parityLock(t),
	)
	parityRequireErrorContains(t, err, "v1.35.0", "v1.37.0")
}

func TestAddonSelectorMismatchIsRejected(t *testing.T) {
	root := parityRepoRoot(t)
	cluster := filepath.Join(root, "capi", "cluster.yaml")

	rbac := filepath.Join(root, "capi", "addons", "rbac-crs.yaml")
	if err := CheckAddons([]string{cluster, rbac}, ""); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(rbac)
	if err != nil {
		t.Fatal(err)
	}

	moved := strings.Replace(
		string(raw),
		"cluster.x-k8s.io/cluster-name: k8labs",
		"cluster.x-k8s.io/cluster-name: someone-else",
		1,
	)
	if moved == string(raw) {
		t.Fatal("fixture selector not found")
	}

	path := filepath.Join(t.TempDir(), "rbac-crs.yaml")
	if err := os.WriteFile(path, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}

	err = CheckAddons([]string{cluster, path}, "")
	parityRequireErrorContains(
		t,
		err,
		"no Cluster in this manifest set carries those labels",
		"someone-else",
	)
}

func TestAddonSecretMissingFromAddonsDirectoryIsRejected(t *testing.T) {
	dir := t.TempDir()
	rbac := filepath.Join(dir, "rbac-secret.yaml")
	cilium := filepath.Join(dir, "cilium-secret.yaml")
	rbacSecret := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: rbac-manifests\n  namespace: default\ntype: addons.cluster.x-k8s.io/resource-set\ndata: {}\n"
	ciliumSecret := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: cilium-manifests-1\n  namespace: default\ntype: addons.cluster.x-k8s.io/resource-set\ndata: {}\n"

	if err := os.WriteFile(rbac, []byte(rbacSecret), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(cilium, []byte(ciliumSecret), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := []string{filepath.Join(parityRepoRoot(t), "capi", "cluster.yaml")}
	for _, path := range parityAddonFiles(t) {
		if filepath.Base(path) != "addon-secrets.yaml" {
			paths = append(paths, path)
		}
	}

	err := CheckAddons(paths, dir)
	parityRequireErrorContains(t, err, "cilium-manifests-2", "coredns-manifests")

	for _, defined := range []string{"Secret rbac-manifests", "Secret cilium-manifests-1,"} {
		if strings.Contains(err.Error(), defined) {
			t.Errorf("defined secret %q reported missing: %v", defined, err)
		}
	}
}

func TestDeepImageReportsMissingFile(t *testing.T) {
	root := parityRepoRoot(t)
	err := CheckImageFiles([]string{filepath.Join(root, "capi", "cluster.yaml")}, t.TempDir())
	parityRequireErrorContains(t, err, "does not exist on this host", "k8labs-base.qcow2")
}

func TestDeepImageAcceptsFileUnderSearchRoot(t *testing.T) {
	root := parityRepoRoot(t)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "k8labs-base.qcow2"), []byte("not a real qcow2"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckImageFiles([]string{filepath.Join(root, "capi", "cluster.yaml")}, dir); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedYAMLIsRejectedWithFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.yaml")

	broken := "apiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\n  bad: indent\n"
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := ParseManifests([]string{path})
	parityRequireErrorContains(t, err, "broken.yaml")
}

func TestDuplicateObjectsAreRejected(t *testing.T) {
	raw, err := os.ReadFile(parityFixture("cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()

	twice := filepath.Join(dir, "cluster-twice.yaml")
	if err := os.WriteFile(twice, append(append(append([]byte{}, raw...), []byte("---\n")...), raw...), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = ParseManifests([]string{twice})
	parityRequireErrorContains(t, err, "ClusterClass hypervisor-cluster-template", "declared more than once")

	first := filepath.Join(dir, "first.yaml")
	second := filepath.Join(dir, "second.yaml")

	if err := os.WriteFile(first, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(second, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = ParseManifests([]string{first, second})
	parityRequireErrorContains(t, err, "ClusterClass hypervisor-cluster-template", "declared more than once")
}

func TestRepeatedManifestPathsAreDeduplicated(t *testing.T) {
	root := parityRepoRoot(t)
	cluster := filepath.Join(root, "capi", "cluster.yaml")

	objects, err := ParseManifests([]string{cluster, cluster})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 7 {
		t.Fatalf("got %d objects, want 7", len(objects))
	}

	paths := []string{cluster, cluster}
	if err := parityValidateManifestFiles(paths, "", ""); err != nil {
		t.Fatal(err)
	}

	cfg := parityShippedConfig(t)
	cl := cfg.Clusters["k8labs"]

	lock := parityLock(t)
	if err := CheckTopology(paths, "k8labs", cl, lock); err != nil {
		t.Fatal(err)
	}

	if err := CheckTemplates(paths, "k8labs", cl, cfg.Global.BaseImage, lock); err != nil {
		t.Fatal(err)
	}
}

func TestClusterNameMismatchIsRejected(t *testing.T) {
	raw, err := os.ReadFile(parityFixture("cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	oldName := "  name: k8labs\n  namespace: default\n  labels:\n    cluster.x-k8s.io/cluster-name: k8labs"
	newName := "  name: renamed\n  namespace: default\n  labels:\n    cluster.x-k8s.io/cluster-name: renamed"

	renamed := strings.Replace(string(raw), oldName, newName, 1)
	if renamed == string(raw) {
		t.Fatal("fixture cluster identity not found")
	}

	path := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(path, []byte(renamed), 0o600); err != nil {
		t.Fatal(err)
	}

	err = CheckSelectedManifestTopology([]string{path}, "k8labs")
	parityRequireErrorContains(t, err, `expects Cluster "k8labs"`, "renamed")

	cfg := parityConfigForManifest(t, path)
	err = CheckTopology([]string{path}, "k8labs", cfg.Clusters["k8labs"], parityLock(t))
	parityRequireErrorContains(t, err, "k8labs")
}

func TestMissingManifestFileNamesPath(t *testing.T) {
	missing := "/nonexistent/cluster.yaml"
	_, err := ParseManifests([]string{missing})
	parityRequireErrorContains(t, err, missing)

	if err := CheckSchemas([]string{missing}); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing manifest error = %v", err)
	}
}
