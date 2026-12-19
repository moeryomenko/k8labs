package validation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDanglingReferenceIssueIncludesSourceAndLocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "class.yaml")

	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: demo, namespace: default}
spec:
  infrastructure:
    templateRef: {apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1, kind: HypervisorClusterTemplate, name: present}
  workers:
    machineDeployments:
      - class: worker
        bootstrap:
          templateRef: {apiVersion: bootstrap.cluster.x-k8s.io/v1alpha1, kind: HypervisorConfigTemplate, name: present}
        infrastructure:
          templateRef: {apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1, kind: HypervisorMachineTemplate, name: missing}
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorClusterTemplate
metadata: {name: present, namespace: default}
---
apiVersion: bootstrap.cluster.x-k8s.io/v1alpha1
kind: HypervisorConfigTemplate
metadata: {name: present, namespace: default}
`
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	err := CheckReferences([]string{path})

	want := path + `: ClusterClass demo: spec.workers.machineDeployments[0].infrastructure.templateRef references HypervisorMachineTemplate "missing", which is not defined in this manifest set`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestTopologyReportsAllVersionAndReplicaMismatches(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		want    []string
	}{
		{
			"version-drift.yaml",
			[]string{
				`spec.topology.version is "v1.32.13" but versions.lock.yaml pins kubernetes.version v1.37.0`,
				`spec.topology.version is "v1.32.13" but clusters.k8labs.kubernetes_version is "v1.37.0"`,
			},
		},
		{
			"replica-mismatch.yaml",
			[]string{
				"MachineDeployment md-0 declares 3 replica(s) but clusters.k8labs.workers[md-0].replicas is 1",
				"spec.topology.workers.machineDeployments sums to 4 replica(s) but clusters.k8labs.workers sums to 2",
			},
		},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			path := parityFixture(tc.fixture)
			cfg := parityConfigForManifest(t, path)
			err := CheckTopology([]string{path}, "k8labs", cfg.Clusters["k8labs"], parityLock(t))

			var issues ManifestError
			if !errors.As(err, &issues) || len(issues) != len(tc.want) {
				t.Fatalf("issues = %#v, err=%v", issues, err)
			}

			for index, want := range tc.want {
				full := path + ": Cluster k8labs: " + want
				if issues[index] != full {
					t.Errorf("issue[%d] = %q, want %q", index, issues[index], full)
				}
			}
		})
	}
}

func TestMissingSpecReportsSchemaAndConfiguredWorkerIssues(t *testing.T) {
	path := parityFixture("missing-spec.yaml")
	cfg := parityConfigForManifest(t, path)

	err := CheckTopology([]string{path}, "k8labs", cfg.Clusters["k8labs"], parityLock(t))
	for _, part := range []string{
		`clusters.k8labs.workers[md-0] has no MachineDeployment named "md-0" in spec.topology.workers.machineDeployments`,
		`clusters.k8labs.workers[md-custom] has no MachineDeployment named "md-custom" in spec.topology.workers.machineDeployments`,
		"spec.topology.workers.machineDeployments sums to 0 replica(s) but clusters.k8labs.workers sums to 2",
	} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("error %v does not contain %q", err, part)
		}
	}
}

func TestTemplateNetworkIssuesMatchLegacyWording(t *testing.T) {
	path := parityFixture("bad-network.yaml")
	cfg := parityConfigForManifest(t, path)

	err := CheckTemplates(
		[]string{path},
		"k8labs",
		cfg.Clusters["k8labs"],
		cfg.Global.BaseImage,
		parityLock(t),
	)
	if err == nil {
		t.Fatal("bad network accepted")
	}

	text := err.Error()
	for _, want := range []string{
		"spec.template.spec.network.gateway 192.168.125.1 is outside spec.template.spec.network.cidr 192.168.124.0/24",
		"spec.template.spec.network.gateway is 192.168.125.1 but clusters.k8labs.network.gateway is 192.168.124.1",
		"spec.template.spec.network.dnsIP 192.168.125.1 is outside spec.template.spec.network.cidr 192.168.124.0/24",
		"spec.template.spec.network.dnsIP is 192.168.125.1 but clusters.k8labs.network.dns is 192.168.124.1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q does not contain %q", text, want)
		}
	}

	if strings.Contains(text, "(network ") {
		t.Fatalf("legacy suffix leaked into error: %q", text)
	}
}

func TestAddonIssuesIncludeResourceSetSourceAndSecretDetail(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "addons.yaml")

	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, namespace: default, labels: {app: lab}}
---
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata: {name: addons, namespace: default}
spec:
  clusterSelector: {matchLabels: {app: lab}}
  resources:
    - kind: Secret
      name: missing-secret
`
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	addons := filepath.Join(dir, "addons")
	if err := os.Mkdir(addons, 0o700); err != nil {
		t.Fatal(err)
	}

	err := CheckAddons([]string{manifest}, addons)

	want := manifest + ": ClusterResourceSet addons: spec.resources references Secret missing-secret, " +
		"which is neither declared in this manifest set nor defined by any Secret in " + addons +
		"; the Secret must exist before the ClusterResourceSet is applied"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}

	selectorErr := CheckAddons([]string{manifest}, "")
	if selectorErr != nil {
		t.Fatalf("matching selector reported %v", selectorErr)
	}

	mismatch := filepath.Join(dir, "mismatch.yaml")
	if err := os.WriteFile(
		mismatch,
		[]byte(strings.Replace(source, "labels: {app: lab}", "labels: {app: other}", 1)),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	err = CheckAddons([]string{mismatch}, "")
	if err == nil || !strings.Contains(
		err.Error(),
		"spec.clusterSelector selects [app=lab] but no Cluster in this manifest set carries those labels (clusters: lab(no cluster-name label))",
	) {
		t.Fatalf("selector mismatch error = %v", err)
	}
}

func TestParseManifestsReadsPathAndReportsDirectory(t *testing.T) {
	dir := t.TempDir()

	_, err := ParseManifests([]string{dir})
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("directory error = %v", err)
	}

	malformed := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(malformed, []byte("apiVersion: v1\nkind: Cluster\nmetadata: {name: x}\n  bad: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = ParseManifests([]string{malformed})
	if err == nil || !strings.HasPrefix(err.Error(), malformed+": document 1: ") {
		t.Fatalf("malformed error = %v", err)
	}
}

func TestParseManifestSetReportsDuplicatesWithObjectCount(t *testing.T) {
	raw, err := os.ReadFile(parityFixture("cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "duplicate.yaml")

	duplicated := append(append(append([]byte{}, raw...), []byte("---\n")...), raw...)
	if err := os.WriteFile(path, duplicated, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ParseManifests([]string{path}); err == nil {
		t.Fatal("ParseManifests accepted duplicate")
	}

	objects, duplicates, err := ParseManifestSet([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 14 || len(duplicates) != 7 {
		t.Fatalf("objects=%d duplicates=%d", len(objects), len(duplicates))
	}

	want := path + ": ClusterClass hypervisor-cluster-template: ClusterClass hypervisor-cluster-template " +
		"is declared more than once in this manifest set; a duplicate apply would reown an object another document owns"
	if duplicates[0] != want {
		t.Fatalf("duplicate[0] = %q, want %q", duplicates[0], want)
	}
}
