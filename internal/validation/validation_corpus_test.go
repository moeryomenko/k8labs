package validation

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/config"
)

const missingNameMessage = "document 1: metadata.name is missing or empty"

func corpusProblems(t *testing.T, paths []string) (int, ManifestError) {
	t.Helper()

	objects, problems, _, err := ParseManifestSetDetailed(paths)
	if err != nil {
		t.Fatal(err)
	}

	return len(objects), problems
}

func TestIdentityIssuesArePerFieldAndOtherDocumentsContinue(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mixed.yaml")

	source := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: valid}\n---\n" +
		"spec: {only: fields}\n---\n- not\n- a\n- map\n"

	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	count, problems := corpusProblems(t, []string{path})

	if count != 1 {
		t.Fatalf("object count = %d, want 1", count)
	}

	want := []string{
		path + ": document 2: apiVersion is missing or empty",
		path + ": document 2: kind is missing or empty",
		path + ": document 2: metadata.name is missing or empty",
		path + ": document 3: document is not a YAML mapping",
	}
	if len(problems) != len(want) {
		t.Fatalf("problems = %#v, want %#v", problems, want)
	}

	for index := range want {
		if problems[index] != want[index] {
			t.Fatalf("problem[%d] = %q, want %q", index, problems[index], want[index])
		}
	}
}

func TestIdentityFieldsRejectScalarsMergesAndCrossDocumentAnchors(t *testing.T) {
	cases := []struct {
		name, source, message string
	}{
		{
			"integer apiVersion",
			"apiVersion: 1\nkind: ConfigMap\nmetadata: {name: x}\n",
			"document 1: apiVersion is missing or empty",
		},
		{
			"boolean name",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: true}\n",
			missingNameMessage,
		},
		{
			"sequence name",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: [x]}\n",
			missingNameMessage,
		},
		{
			"literal metadata",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: null\n",
			missingNameMessage,
		},
		{
			"merge key is not expanded",
			"defaults: &d\n  name: merged\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  <<: *d\n",
			missingNameMessage,
		},
		{
			"duplicate root key",
			"apiVersion: v1\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n",
			`document 1: duplicate entry with key "apiVersion"`,
		},
		{
			"duplicate nested key",
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  name: y\n",
			`document 1: metadata: duplicate entry with key "name" at line 4 column 3`,
		},
		{
			"cross document anchor",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: &m {name: one}\n---\napiVersion: v1\nkind: Secret\nmetadata: *m\n",
			"document 2: unknown anchor at line 7 column 11",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeLegacyManifest(t, "fixture.yaml", tc.source)
			_, problems := corpusProblems(t, []string{path})

			if len(problems) != 1 || !strings.HasSuffix(problems[0], tc.message) {
				t.Fatalf("problems = %#v, want suffix %q", problems, tc.message)
			}
		})
	}
}

func TestSameDocumentAnchorAndTagsStillParse(t *testing.T) {
	source := "apiVersion: !!str v1\nkind: !!str ConfigMap\nmetadata: &m\n  name: one\ndata:\n  copy: *m\n"
	path := writeLegacyManifest(t, "fixture.yaml", source)

	objects, err := ParseManifests([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 1 || objects[0].Metadata.Name != "one" {
		t.Fatalf("objects = %#v", objects)
	}
}

func TestSchemaReportsAllIssuesForAKind(t *testing.T) {
	cases := []struct {
		name, source string
		want         []string
	}{
		{
			"empty cluster class spec",
			"apiVersion: cluster.x-k8s.io/v1beta2\nkind: ClusterClass\nmetadata: {name: c}\nspec: {}\n",
			[]string{
				"spec.infrastructure is missing",
				"spec.controlPlane is missing",
				"spec.workers is missing",
			},
		},
		{
			"cluster template images and network",
			"apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1\nkind: HypervisorClusterTemplate\nmetadata: {name: t}\nspec: {template: {spec: {images: []}}}\n",
			[]string{
				"spec.template.spec.images must name at least one image",
				"spec.template.spec.network is missing",
			},
		},
		{
			"cluster resource set selector and resources",
			"apiVersion: addons.cluster.x-k8s.io/v1beta2\nkind: ClusterResourceSet\nmetadata: {name: r}\nspec: {resources: []}\n",
			[]string{
				"spec.clusterSelector is missing",
				"spec.resources must name at least one resource Secret",
			},
		},
		{
			"machine template null and string sizes",
			"apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1\nkind: HypervisorMachineTemplate\nmetadata: {name: m}\nspec: {template: {spec: {cpu: null, ram: '4', disk: 1.5}}}\n",
			[]string{
				"spec.template.spec.cpu must be a positive integer",
				"spec.template.spec.ram must be a positive integer",
				"spec.template.spec.disk must be a positive integer",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeLegacyManifest(t, "fixture.yaml", tc.source)

			err := CheckSchemas([]string{path})
			if err == nil {
				t.Fatal("invalid schema accepted")
			}

			text := err.Error()
			last := -1

			for _, message := range tc.want {
				index := strings.Index(text, message)
				if index < 0 || index <= last {
					t.Errorf("message %q missing or out of order in %q", message, text)
				}

				last = index
			}
		})
	}
}

func TestValidateManifestsReportsLayersInLegacyOrder(t *testing.T) {
	path := writeLegacyManifest(t, "mixed.yaml", `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: c}
spec:
  infrastructure: {templateRef: {apiVersion: v1, kind: Missing, name: m}}
  workers: {machineDeployments: [{class: w}]}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, namespace: default, labels: {cluster.x-k8s.io/cluster-name: wrong}}
spec:
  topology:
    classRef: {name: c}
    version: v1.30.0
    controlPlane: {replicas: 2}
    workers:
      machineDeployments:
        - {name: w, class: nope, replicas: 3}
---
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata: {name: crs}
spec:
  clusterSelector: {matchLabels: {x: y}}
  resources: [{kind: Secret, name: missing}]
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, namespace: default, labels: {cluster.x-k8s.io/cluster-name: wrong}}
spec:
  topology:
    classRef: {name: c}
    version: v1.30.0
    controlPlane: {replicas: 2}
    workers:
      machineDeployments:
        - {name: w, class: nope, replicas: 3}
`)

	rawConfig, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Parse(rawConfig)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cl := cfg.Clusters[legacyClusterName]

	_, problems, err := ValidateManifests([]string{path}, ValidateOptions{
		Cluster:   &cl,
		ConfigKey: legacyClusterName,
		Lock:      lock,
		BaseImage: cfg.Global.BaseImage,
		Expected:  legacyClusterName,
	})
	if err != nil {
		t.Fatal(err)
	}

	order := []string{
		"spec.controlPlane is missing",
		"spec.workers.machineDeployments[0].bootstrap is missing",
		"references Missing \"m\"",
		"is declared more than once",
		"the configuration expects Cluster",
		"spec.clusterSelector selects",
		"Cluster name \"lab\" does not match",
	}
	text := problems.Error()
	last := -1

	for _, part := range order {
		index := strings.Index(text, part)
		if index < 0 || index <= last {
			t.Fatalf("layer marker %q missing or out of order in %q", part, text)
		}

		last = index
	}
}

func TestAddonSelectorPreservesYAMLOrderAndRendersNonStringsEmpty(t *testing.T) {
	base := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: lab
  labels:
    app: other
---
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata: {name: crs}
spec:
  clusterSelector:
    matchLabels:
      z: %s
      a: %s
  resources:
    - kind: Secret
      name: addon
`

	for _, tc := range []struct {
		name, first, second, wants string
	}{
		{"ordered strings", `"1"`, `"2"`, "selects [z=1, a=2]"},
		{"non strings render empty", "1", "true", "selects [z=, a=]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := strings.ReplaceAll(base, "%s", tc.first)
			source = strings.Replace(source, "a: "+tc.first, "a: "+tc.second, 1)

			path := writeLegacyManifest(t, "addons.yaml", source)
			err := CheckAddons([]string{path}, "")

			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("error = %v, want %q", err, tc.wants)
			}
		})
	}
}

func TestAddonDiskScanSkipsMalformedFilesAndFindsYML(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.yaml")

	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, labels: {app: lab}}
---
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata: {name: addons}
spec: {clusterSelector: {matchLabels: {app: lab}}, resources: [{kind: Secret, name: addon}]}
`
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	addons := filepath.Join(dir, "addons")
	if err := os.MkdirAll(filepath.Join(addons, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(addons, "nested", "secret.yml"),
		[]byte("apiVersion: v1\nkind: Secret\nmetadata: {name: addon}\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(addons, "broken.yaml"),
		[]byte("apiVersion: v1\nkind: Secret\nmetadata: {name: addon\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := CheckAddons([]string{manifest}, addons); err != nil {
		t.Fatal(err)
	}
}

func TestTopologyReportsDeclaredClassesInManifestOrder(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: z}
spec: {workers: {machineDeployments: []}}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: a}
spec: {workers: {machineDeployments: []}}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, labels: {cluster.x-k8s.io/cluster-name: lab}}
spec: {topology: {classRef: {name: missing}, workers: {machineDeployments: []}}}
`
	path := writeLegacyManifest(t, "topology.yaml", source)

	err := CheckManifestTopology([]string{path})
	if err == nil || !strings.Contains(err.Error(), "(declared: z, a)") {
		t.Fatalf("error = %v, want declared classes in manifest order", err)
	}
}

func TestTopologyNamespacePresenceDiffersFromEmptyString(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: c}
spec: {workers: {machineDeployments: []}}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, namespace: "", labels: {cluster.x-k8s.io/cluster-name: lab}}
spec: {topology: {classRef: {name: c}, workers: {machineDeployments: []}}}
`
	path := writeLegacyManifest(t, "topology.yaml", source)

	err := CheckManifestTopology([]string{path})
	if err == nil ||
		!strings.Contains(err.Error(), `lives in namespace "" but ClusterClass c lives in namespace "<none>"`) {
		t.Fatalf("error = %v, want namespace presence mismatch", err)
	}
}

func TestTopologyNamesUnnamedWorkerDeployments(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: c}
spec: {workers: {machineDeployments: [{class: w}]}}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: lab, labels: {cluster.x-k8s.io/cluster-name: lab}}
spec: {topology: {classRef: {name: c}, workers: {machineDeployments: [{class: w}, {class: w}]}}}
`
	path := writeLegacyManifest(t, "topology.yaml", source)

	err := CheckManifestTopology([]string{path})
	if err == nil || !strings.Contains(err.Error(), `name "<unnamed>" is declared twice`) {
		t.Fatalf("error = %v, want unnamed deployment duplicate", err)
	}
}

func TestNetworkPrefixParsingMatchesRustIntegerParser(t *testing.T) {
	for _, input := range []string{
		validationCIDR,
		"192.168.124.0/+24",
		"192.168.124.0/024",
		" 192.168.124.0 / 24 ",
		"0.0.0.0/0",
	} {
		prefix, ok := parseIPv4Network(input)
		if !ok || prefix.Bits() != 24 && input != "0.0.0.0/0" {
			t.Errorf("parseIPv4Network(%q) = %v, %v", input, prefix, ok)
		}
	}

	for _, input := range []string{"192.168.124.5/24", "192.168.124.0/33", "192.168.124.0/+", "::1/128"} {
		if _, ok := parseIPv4Network(input); ok {
			t.Errorf("parseIPv4Network(%q) accepted", input)
		}
	}
}

func TestLegacyFileNameNormalizesTrailingDot(t *testing.T) {
	cases := map[string]string{
		"some/dir/.":                 "dir",
		"some/dir/..":                "",
		"build/k8labs-base.qcow2/":   "k8labs-base.qcow2",
		"/":                          "",
		".":                          "",
		"build/k8labs-base.qcow2":    "k8labs-base.qcow2",
		strings.Repeat("a", 1) + "/": "a",
	}
	for input, want := range cases {
		if got := legacyFileName(input); got != want {
			t.Errorf("legacyFileName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDeepImageEmptyPathReportsDiagnosticInsteadOfIOError(t *testing.T) {
	path := writeLegacyManifest(t, "image.yaml", `apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorClusterTemplate
metadata: {name: t}
spec: {template: {spec: {images: [{path: ""}]}}}
`)

	var issues ManifestError

	err := CheckImageFiles([]string{path}, "")
	if !errors.As(err, &issues) || len(issues) != 1 ||
		!strings.Contains(issues[0], `images[0].path "" does not exist on this host`) {
		t.Fatalf("error = %v, want missing image diagnostic", err)
	}
}

func TestSchemaRejectsUintOverflowReplicas(t *testing.T) {
	overflow := strconv.FormatUint(^uint64(0), 10)
	path := writeLegacyManifest(t, "cluster.yaml", strings.Replace(
		legacyClusterManifest,
		"replicas: 1",
		"replicas: "+overflow,
		1,
	))

	if err := CheckSchemas([]string{path}); err == nil {
		t.Fatal("overflow replicas accepted")
	}
}
