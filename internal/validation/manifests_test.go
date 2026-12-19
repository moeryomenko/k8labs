package validation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/config"
)

func TestManifestObjects(t *testing.T) {
	objs, err := ParseManifests([]string{capiClusterYamlPath})
	if err != nil {
		t.Fatal(err)
	}

	if len(objs) == 0 {
		t.Fatal("empty manifest")
	}

	p := filepath.Join(t.TempDir(), "dup.yaml")

	b := []byte(
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n",
	)
	if err = os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = ParseManifests([]string{p}); err == nil {
		t.Fatal("duplicate accepted")
	}

	b = []byte(
		"apiVersion: example/v1\nkind: Widget\nmetadata: {name: x}\n---\napiVersion: example/v2\nkind: Widget\nmetadata: {name: x}\n",
	)
	if err = os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = ParseManifests([]string{p}); err == nil {
		t.Fatal("duplicate across API versions accepted")
	}
}

func TestClusterClassOptionalMachineReferenceSchema(t *testing.T) {
	const base = `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: demo}
spec:
  infrastructure: {templateRef: {kind: Infra, name: infra}}
  controlPlane:
    templateRef: {kind: Control, name: control}
    machineInfrastructure: {templateRef: {kind: Machine, name: machine}}
  workers:
    machineDeployments:
      - class: worker
        bootstrap: {templateRef: {kind: Bootstrap, name: bootstrap}}
        infrastructure: {templateRef: {kind: Machine, name: worker}}
`
	for _, tc := range []struct {
		name, content string
		valid         bool
	}{
		{"valid", base, true},
		{"missing machine name", strings.Replace(base, "kind: Machine, name: machine", "kind: Machine", 1), false},
		{"empty api version", strings.Replace(base, "kind: Bootstrap, name: bootstrap", "kind: Bootstrap, name: bootstrap, apiVersion: '  '", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "class.yaml")
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := CheckSchemas([]string{p}); (err == nil) != tc.valid {
				t.Fatalf("CheckSchemas: %v", err)
			}
		})
	}
}

func TestUnresolvedTemplateReference(t *testing.T) {
	p := filepath.Join(t.TempDir(), "reference.yaml")

	b := []byte(
		"apiVersion: v1\nkind: ClusterClass\nmetadata: {name: demo, namespace: default}\nspec:\n  infrastructure:\n    templateRef: {kind: HypervisorClusterTemplate, name: missing}\n",
	)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckReferences([]string{p}); err == nil {
		t.Fatal("missing template accepted")
	}
}

func TestRepositoryReferences(t *testing.T) {
	if err := CheckSchemas([]string{capiClusterYamlPath}); err != nil {
		t.Fatal(err)
	}

	if err := CheckReferences([]string{capiClusterYamlPath}); err != nil {
		t.Fatal(err)
	}

	if err := CheckManifestTopology([]string{capiClusterYamlPath}); err != nil {
		t.Fatal(err)
	}
}

func TestControlPlaneReferenceRequiresProviderGroup(t *testing.T) {
	b, err := os.ReadFile(capiClusterYamlPath)
	if err != nil {
		t.Fatal(err)
	}

	changed := strings.Replace(string(b), "apiGroup: infrastructure.cluster.x-k8s.io", "apiVersion: v1", 1)
	if changed == string(b) {
		t.Fatal("fixture reference missing")
	}

	p := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(p, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckReferences([]string{p}); err == nil || !strings.Contains(err.Error(), "provider group") {
		t.Fatalf("invalid provider group accepted: %v", err)
	}
}

func TestManifestTopologyRejectsWrongSelectorAndWorkerClass(t *testing.T) {
	const source = `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: demo, namespace: default}
spec: {workers: {machineDeployments: [{class: worker}]}}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, namespace: default, labels: {cluster.x-k8s.io/cluster-name: lab}}
spec: {topology: {classRef: {name: demo}, workers: {machineDeployments: [{name: w, class: worker}]}}}
`
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"valid", source, true},
		{"selector", strings.Replace(source, "cluster-name: lab", "cluster-name: wrong", 1), false},
		{"class", strings.Replace(source, "name: w, class: worker", "name: w, class: missing", 1), false},
		{"namespace", strings.Replace(source, "name: lab, namespace: default", "name: lab, namespace: other", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cluster.yaml")
			if err := os.WriteFile(p, []byte(tc.input), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := CheckManifestTopology([]string{p}); (err == nil) != tc.valid {
				t.Fatalf("CheckManifestTopology: %v", err)
			}
		})
	}
}

func TestTopologyIssuesKeepSourceForNamespacedObjects(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.yaml"), filepath.Join(dir, "second.yaml")

	makeSet := func(namespace, class, label string) []byte {
		return []byte(
			fmt.Sprintf(
				"apiVersion: cluster.x-k8s.io/v1beta2\nkind: ClusterClass\nmetadata: {name: %s, namespace: %s}\nspec: {workers: {machineDeployments: []}}\n---\napiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\nmetadata: {name: shared, namespace: %s, labels: {cluster.x-k8s.io/cluster-name: %s}}\nspec: {topology: {classRef: {name: %s}, workers: {machineDeployments: []}}}\n",
				class,
				namespace,
				namespace,
				label,
				class,
			),
		)
	}
	if err := os.WriteFile(first, makeSet("a", "class-a", "wrong"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(second, makeSet("b", "class-b", "shared"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := CheckManifestTopology([]string{first, second})

	var issues ManifestError
	if !errors.As(err, &issues) || len(issues) != 1 || !strings.HasPrefix(issues[0], first+": Cluster shared:") {
		t.Fatalf("wrong source: %v", err)
	}
}

func TestAddonsFindsSecretsInNestedDirectories(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.yaml")

	source := `apiVersion: v1
kind: Cluster
metadata: {name: lab, labels: {app: lab}}
---
apiVersion: v1
kind: ClusterResourceSet
metadata: {name: addons}
spec: {clusterSelector: {matchLabels: {app: lab}}, resources: [{kind: Secret, name: addon}]}
`
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	addons := filepath.Join(dir, "addons")
	if err := os.MkdirAll(filepath.Join(addons, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(addons, "secrets", "secret.yaml"), []byte("apiVersion: v1\nkind: Secret\nmetadata: {name: addon}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckAddons([]string{manifest}, addons); err != nil {
		t.Fatal(err)
	}
}

func TestDeepImageRequiresAbsolutePathOrSearchRoot(t *testing.T) {
	p := filepath.Join(t.TempDir(), "image.yaml")

	source := "apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1\nkind: HypervisorClusterTemplate\nmetadata: {name: sample}\nspec: {template: {spec: {images: [{path: ../../k8labs.yaml}]}}}\n"
	if err := os.WriteFile(p, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckImageFiles([]string{p}, ""); err == nil {
		t.Fatal("relative image accepted without search root")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	if err := CheckImageFiles([]string{p}, root); err != nil {
		t.Fatal(err)
	}
}

func TestDeepImageReportsEveryMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "image.yaml")

	source := "apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1\nkind: HypervisorClusterTemplate\nmetadata: {name: sample}\nspec: {template: {spec: {images: [{path: /missing/a}, {path: /missing/b}]}}}\n"
	if err := os.WriteFile(p, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	var issues ManifestError
	if err := CheckImageFiles([]string{p}, ""); !errors.As(err, &issues) || len(issues) != 2 ||
		!strings.Contains(issues[0], "images[0]") ||
		!strings.Contains(issues[1], "images[1]") {
		t.Fatalf("missing diagnostics: %v", err)
	}
}

func TestTopologyMatchesRepository(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if err = CheckTopology([]string{capiClusterYamlPath}, "k8labs", c.Clusters["k8labs"], lock); err != nil {
		t.Fatal(err)
	}

	if err = CheckTemplates([]string{capiClusterYamlPath}, "k8labs", c.Clusters["k8labs"], c.Global.BaseImage, lock); err != nil {
		t.Fatal(err)
	}

	bad := c.Clusters["k8labs"]

	bad.KubernetesVersion = "v0"
	if err = CheckTopology([]string{capiClusterYamlPath}, "k8labs", bad, lock); err == nil {
		t.Fatal("wrong version accepted")
	}
}

func TestTemplateRejectsMachineDrift(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cl := c.Clusters["k8labs"]

	cl.ControlPlane.RAM++
	if err = CheckTemplates([]string{capiClusterYamlPath}, "k8labs", cl, c.Global.BaseImage, lock); err == nil {
		t.Fatal("machine drift accepted")
	}
}

func TestTemplateRejectsDNSDifferentFromGateway(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	manifest, err := os.ReadFile(capiClusterYamlPath)
	if err != nil {
		t.Fatal(err)
	}

	cl := c.Clusters["k8labs"]
	cl.Network.DNS = "192.168.124.2"

	changed := strings.Replace(string(manifest), "dnsIP: "+cl.Network.Gateway, "dnsIP: "+cl.Network.DNS, 1)
	if changed == string(manifest) {
		t.Fatal("fixture DNS not found")
	}

	p := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(p, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckTemplates([]string{p}, "k8labs", cl, c.Global.BaseImage, lock); err == nil ||
		!strings.Contains(err.Error(), "dnsIP") {
		t.Fatalf("DNS drift accepted: %v", err)
	}
}
