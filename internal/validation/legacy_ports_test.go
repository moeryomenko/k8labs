package validation

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const legacyClusterName = "k8labs"

func writeLegacyManifest(t *testing.T, name, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

const legacyClusterClassManifest = `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
  namespace: default
spec:
  infrastructure:
    templateRef:
      apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: HypervisorClusterTemplate
      name: hypervisor-cluster
  controlPlane:
    templateRef:
      apiVersion: controlplane.cluster.x-k8s.io/v1alpha1
      kind: HypervisorControlPlaneTemplate
      name: hypervisor-control-plane-template
  workers:
    machineDeployments:
      - class: default-worker
        bootstrap:
          templateRef:
            apiVersion: bootstrap.cluster.x-k8s.io/v1alpha1
            kind: HypervisorConfigTemplate
            name: hypervisor-worker-bootstrap-template
        infrastructure:
          templateRef:
            apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
            kind: HypervisorMachineTemplate
            name: hypervisor-worker-machine-template
`

const legacyClusterManifest = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
  namespace: default
  labels:
    cluster.x-k8s.io/cluster-name: k8labs
spec:
  topology:
    classRef:
      name: hypervisor-cluster-template
    version: v1.37.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - name: md-0
          class: default-worker
          replicas: 1
`

func TestLegacyYAMLMultiDocumentStreamSkipsCommentOnlyDocuments(t *testing.T) {
	source := `---
# only a comment
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: one
---
---
apiVersion: v1
kind: Secret
metadata:
  name: two
`
	path := writeLegacyManifest(t, "fixture.yaml", source)

	documents, err := manifestObjectsInFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(documents) != 2 {
		t.Fatalf("got %d documents, want 2", len(documents))
	}

	if documents[0].object.Metadata.Name != "one" ||
		documents[0].object.Kind != "ConfigMap" ||
		documents[0].document != 2 {
		t.Fatalf("first document = %+v", documents[0])
	}

	if documents[1].object.Metadata.Name != "two" ||
		documents[1].object.Kind != "Secret" ||
		documents[1].document != 4 {
		t.Fatalf("second document = %+v", documents[1])
	}

	objects, err := ParseManifests([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 2 {
		t.Fatalf("ParseManifests returned %d objects, want 2", len(objects))
	}
}

func TestLegacyYAMLMalformedYAMLIsReportedWithPath(t *testing.T) {
	path := writeLegacyManifest(t, "bad.yaml", "a: [unclosed")

	_, err := ParseManifests([]string{path})
	if err == nil || !strings.Contains(err.Error(), "bad.yaml") {
		t.Fatalf("error = %v, want path bad.yaml", err)
	}
}

func TestLegacyYAMLNonMappingDocumentIsFlagged(t *testing.T) {
	path := writeLegacyManifest(t, "list.yaml", "- one\n- two\n")

	_, err := ParseManifests([]string{path})
	if err == nil {
		t.Fatal("non-mapping document accepted")
	}

	if !strings.Contains(err.Error(), path) ||
		!strings.Contains(err.Error(), "document is not a YAML mapping") {
		t.Fatalf("error = %v", err)
	}
}

func TestLegacyYAMLIdentityReportsMissingFields(t *testing.T) {
	path := writeLegacyManifest(t, "missing.yaml", "spec:\n  value: 1\n")

	_, err := ParseManifests([]string{path})
	if err == nil {
		t.Fatal("missing identity accepted")
	}

	for _, part := range []string{
		path,
		"apiVersion is missing or empty",
		"kind is missing or empty",
		"metadata.name is missing or empty",
	} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}
}

func TestLegacyYAMLLookupAddressesListElements(t *testing.T) {
	source := `spec:
  workers:
    machineDeployments:
      - name: md-0
        class: default-worker
      - name: md-custom
`

	var document map[string]any
	if err := yaml.Unmarshal([]byte(source), &document); err != nil {
		t.Fatal(err)
	}

	if got := lookupPath(document, "spec.workers.machineDeployments[0].name"); got != "md-0" {
		t.Fatalf("first name = %v, want md-0", got)
	}

	if got := lookupPath(document, "spec.workers.machineDeployments[0].class"); got != "default-worker" {
		t.Fatalf("first class = %v, want default-worker", got)
	}

	if got := lookupPath(document, "spec.workers.machineDeployments[5].name"); got != nil {
		t.Fatalf("out-of-range lookup = %v, want nil", got)
	}

	if got := lookupPath(document, "spec.workers.machineDeployments[1].class"); got != nil {
		t.Fatalf("missing second class = %v, want nil", got)
	}

	if got := lookupPath(document, "spec.missing.deployments[0]"); got != nil {
		t.Fatalf("missing path lookup = %v, want nil", got)
	}
}

func TestLegacyYAMLLabelsAndNamespaceAreExtracted(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
  namespace: default
  labels:
    cluster.x-k8s.io/cluster-name: k8labs
`
	path := writeLegacyManifest(t, "cluster.yaml", source)

	objects, err := ParseManifests([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 1 {
		t.Fatalf("got %d objects, want 1", len(objects))
	}

	object := objects[0]
	if object.Metadata.Namespace != "default" || object.Metadata.Name != legacyClusterName {
		t.Fatalf("identity = %+v", object)
	}

	raw, err := loadObjects([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(raw) != 1 {
		t.Fatalf("got %d raw objects, want 1", len(raw))
	}

	if got := lookup(raw[0], "metadata", "name"); got != legacyClusterName {
		t.Fatalf("metadata.name = %v", got)
	}

	if got := lookup(raw[0], "metadata", "labels", "cluster.x-k8s.io/cluster-name"); got != legacyClusterName {
		t.Fatalf("cluster-name label = %v", got)
	}

	if got := lookup(raw[0], "spec"); got != nil {
		t.Fatalf("spec = %v, want nil", got)
	}

	if got := manifestDisplayID(raw[0]); got != "Cluster k8labs" {
		t.Fatalf("display id = %q", got)
	}
}

func TestLegacySchemaClusterWithTopologyIsAccepted(t *testing.T) {
	path := writeLegacyManifest(t, "cluster.yaml", legacyClusterManifest)
	if _, err := ParseManifests([]string{path}); err != nil {
		t.Fatal(err)
	}

	if err := CheckSchemas([]string{path}); err != nil {
		t.Fatalf("valid cluster rejected: %v", err)
	}
}

func TestLegacySchemaClusterWithoutSpecIsRejected(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: test
`
	path := writeLegacyManifest(t, "cluster.yaml", source)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec is missing") {
		t.Fatalf("error = %v, want spec is missing", err)
	}
}

func TestLegacySchemaClusterWithoutTopologyVersionIsRejected(t *testing.T) {
	source := strings.Replace(legacyClusterManifest, "    version: v1.37.0\n", "", 1)
	if source == legacyClusterManifest {
		t.Fatal("version line not found")
	}

	path := writeLegacyManifest(t, "cluster.yaml", source)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.topology.version is missing") {
		t.Fatalf("error = %v, want cluster topology failure", err)
	}
}

func TestLegacySchemaClusterWithoutClusterNameLabelIsRejected(t *testing.T) {
	source := strings.Replace(
		legacyClusterManifest,
		"  labels:\n    cluster.x-k8s.io/cluster-name: k8labs\n",
		"",
		1,
	)
	if source == legacyClusterManifest {
		t.Fatal("labels block not found")
	}

	path := writeLegacyManifest(t, "cluster.yaml", source)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "cluster.x-k8s.io/cluster-name") {
		t.Fatalf("error = %v, want cluster-name label failure", err)
	}
}

func TestLegacySchemaUnknownKindOnlyNeedsIdentity(t *testing.T) {
	source := `apiVersion: batch/v1
kind: Job
metadata:
  name: smoke
spec:
  anything: goes
`
	path := writeLegacyManifest(t, "job.yaml", source)

	objects, err := ParseManifests([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 1 || objects[0].Kind != "Job" {
		t.Fatalf("objects = %+v", objects)
	}

	if err := CheckSchemas([]string{path}); err != nil {
		t.Fatalf("unknown kind rejected: %v", err)
	}
}

func TestLegacySchemaMachineTemplateRequiresPositiveSizes(t *testing.T) {
	base := `apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorMachineTemplate
metadata:
  name: hypervisor-worker-machine-template
spec:
  template:
    spec:
      cpu: 0
      ram: 4096
`
	path := writeLegacyManifest(t, "machine.yaml", base)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "cpu must be a positive integer") {
		t.Fatalf("error = %v, want cpu positive integer failure", err)
	}

	missingDisk := strings.Replace(base, "      cpu: 0\n", "      cpu: 2\n", 1)
	if missingDisk == base {
		t.Fatal("cpu line not found")
	}

	path = writeLegacyManifest(t, "machine-missing-disk.yaml", missingDisk)

	err = CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "disk must be a positive integer") {
		t.Fatalf("error = %v, want disk positive integer failure", err)
	}
}

func TestLegacySchemaClusterResourceSetRequiresSelectorAndResources(t *testing.T) {
	base := `apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata:
  name: rbac-crs
spec:
  resources: []
`
	path := writeLegacyManifest(t, "crs.yaml", base)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.clusterSelector is missing") {
		t.Fatalf("error = %v, want clusterSelector failure", err)
	}

	withSelector := `apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata:
  name: rbac-crs
spec:
  clusterSelector:
    matchLabels:
      app: lab
  resources: []
`
	path = writeLegacyManifest(t, "crs-resources.yaml", withSelector)

	err = CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.resources must name at least one resource Secret") {
		t.Fatalf("error = %v, want resources failure", err)
	}
}

func TestLegacySchemaClusterTemplateRequiresImagesAndNetwork(t *testing.T) {
	base := `apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorClusterTemplate
metadata:
  name: hypervisor-cluster
spec:
  template:
    spec:
      images: []
`
	path := writeLegacyManifest(t, "template.yaml", base)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.template.spec.images must name at least one image") {
		t.Fatalf("error = %v, want images failure", err)
	}

	noNetwork := `apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorClusterTemplate
metadata:
  name: hypervisor-cluster
spec:
  template:
    spec:
      images:
        - version: v1.37.0
          path: /host-state/images/k8labs-base.qcow2
`
	path = writeLegacyManifest(t, "template-no-network.yaml", noNetwork)

	err = CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.template.spec.network is missing") {
		t.Fatalf("error = %v, want network failure", err)
	}
}

func TestLegacySchemaClusterClassRequiresTemplateRefs(t *testing.T) {
	base := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
spec:
  infrastructure: {}
  controlPlane: {}
  workers:
    machineDeployments:
      - class: default-worker
`
	path := writeLegacyManifest(t, "class.yaml", base)

	err := CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.infrastructure.templateRef is missing") {
		t.Fatalf("error = %v, want infrastructure templateRef failure", err)
	}

	missingWorkerBootstrap := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
spec:
  infrastructure:
    templateRef:
      kind: HypervisorClusterTemplate
      name: hypervisor-cluster
  controlPlane:
    templateRef:
      kind: HypervisorControlPlaneTemplate
      name: hypervisor-control-plane-template
  workers:
    machineDeployments:
      - class: default-worker
        infrastructure:
          templateRef:
            kind: HypervisorMachineTemplate
            name: hypervisor-worker-machine-template
`
	path = writeLegacyManifest(t, "class-worker.yaml", missingWorkerBootstrap)

	err = CheckSchemas([]string{path})
	if err == nil || !strings.Contains(err.Error(), "spec.workers.machineDeployments[0].bootstrap is missing") {
		t.Fatalf("error = %v, want worker reference failure", err)
	}
}

func TestLegacyCAPIDanglingClassReferenceIsReported(t *testing.T) {
	path := writeLegacyManifest(t, "class.yaml", legacyClusterClassManifest)
	err := CheckReferences([]string{path})

	var issues ManifestError
	if !errors.As(err, &issues) || len(issues) != 4 {
		t.Fatalf("issues = %#v, err = %v", issues, err)
	}

	for _, name := range []string{
		"hypervisor-cluster",
		"hypervisor-control-plane-template",
		"hypervisor-worker-bootstrap-template",
		"hypervisor-worker-machine-template",
	} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not contain %q", err, name)
		}
	}
}

func TestLegacyCAPIDuplicateObjectIsReported(t *testing.T) {
	source := legacyClusterManifest + "---\n" + legacyClusterManifest
	path := writeLegacyManifest(t, "duplicate.yaml", source)

	objects, duplicates, err := ParseManifestSet([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 2 || len(duplicates) != 1 {
		t.Fatalf("objects=%d duplicates=%d", len(objects), len(duplicates))
	}

	if !strings.Contains(duplicates[0], "Cluster k8labs") ||
		!strings.Contains(duplicates[0], "declared more than once") {
		t.Fatalf("duplicate = %q", duplicates[0])
	}
}

func TestLegacyCAPIClusterMustMatchConfigurationName(t *testing.T) {
	path := writeLegacyManifest(t, "cluster.yaml", legacyClusterManifest)

	err := CheckSelectedManifestTopology([]string{path}, "other")
	if err == nil || !strings.Contains(err.Error(), "expects Cluster") ||
		!strings.Contains(err.Error(), legacyClusterName) {
		t.Fatalf("error = %v, want expects Cluster failure", err)
	}
}

func TestLegacyCAPIUndeclaredWorkerClassIsReported(t *testing.T) {
	cluster := strings.Replace(legacyClusterManifest, "class: default-worker", "class: nonexistent", 1)
	if cluster == legacyClusterManifest {
		t.Fatal("worker class not found")
	}

	path := writeLegacyManifest(
		t,
		"set.yaml",
		legacyClusterClassManifest+"---\n"+cluster,
	)

	err := CheckSelectedManifestTopology([]string{path}, legacyClusterName)
	if err == nil || !strings.Contains(err.Error(), "is not declared by ClusterClass") {
		t.Fatalf("error = %v, want undeclared worker class failure", err)
	}
}

func TestLegacyCAPINamespaceMismatchIsReported(t *testing.T) {
	cluster := strings.Replace(legacyClusterManifest, "namespace: default", "namespace: other", 1)
	if cluster == legacyClusterManifest {
		t.Fatal("cluster namespace not found")
	}

	path := writeLegacyManifest(
		t,
		"set.yaml",
		legacyClusterClassManifest+"---\n"+cluster,
	)

	err := CheckManifestTopology([]string{path})
	if err == nil || !strings.Contains(err.Error(), "lives in namespace") ||
		!strings.Contains(err.Error(), "namespace") {
		t.Fatalf("error = %v, want namespace mismatch failure", err)
	}
}

func TestLegacyCAPIApiVersionReferenceRequiresAGroup(t *testing.T) {
	tests := []struct {
		name     string
		ref      manifestReference
		wantPart string
	}{
		{
			name:     "missing api version",
			ref:      manifestReference{location: "spec.infrastructure.templateRef"},
			wantPart: "must name a provider apiVersion or apiGroup",
		},
		{
			name: "core version rejected",
			ref: manifestReference{
				location:      "spec.infrastructure.templateRef",
				apiVersion:    "v1",
				hasAPIVersion: true,
			},
			wantPart: "provider group",
		},
		{
			name: "group version accepted",
			ref: manifestReference{
				location:      "spec.topology.classRef",
				apiVersion:    "cluster.x-k8s.io/v1beta2",
				hasAPIVersion: true,
			},
		},
		{
			name: "group only accepted",
			ref: manifestReference{
				location:      "spec.template.spec.machineTemplate.spec.infrastructureRef",
				apiVersion:    "infrastructure.cluster.x-k8s.io/",
				hasAPIVersion: true,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			message := referenceAPIVersionIssue(tc.ref)
			if tc.wantPart == "" {
				if message != "" {
					t.Fatalf("message = %q, want empty", message)
				}

				return
			}

			if !strings.Contains(message, tc.wantPart) {
				t.Fatalf("message = %q, want %q", message, tc.wantPart)
			}
		})
	}
}

func TestLegacyCrossRefCIDRParserRejectsHostAddresses(t *testing.T) {
	tests := []struct {
		input string
		want  string
		valid bool
	}{
		{validationCIDR, validationCIDR, true},
		{"192.168.124.5/24", "", false},
		{"192.168.124.0", "", false},
		{"192.168.124.0/33", "", false},
		{"not-a-cidr/24", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			prefix, ok := parseIPv4Network(tc.input)
			if ok != tc.valid {
				t.Fatalf("parseIPv4Network(%q) ok = %v, want %v", tc.input, ok, tc.valid)
			}

			if tc.valid && prefix.String() != tc.want {
				t.Fatalf("parseIPv4Network(%q) = %s, want %s", tc.input, prefix, tc.want)
			}
		})
	}
}

func TestLegacyCrossRefOverlapDetectionIsSymmetric(t *testing.T) {
	wide, ok := parseIPv4Network("192.168.0.0/16")
	if !ok {
		t.Fatal("wide network did not parse")
	}

	narrow, ok := parseIPv4Network(validationCIDR)
	if !ok {
		t.Fatal("narrow network did not parse")
	}

	other, ok := parseIPv4Network("10.0.0.0/24")
	if !ok {
		t.Fatal("other network did not parse")
	}

	if !wide.Overlaps(narrow) || !narrow.Overlaps(wide) {
		t.Fatalf("overlap not symmetric: wide=%v narrow=%v", wide.Overlaps(narrow), narrow.Overlaps(wide))
	}

	if narrow.Overlaps(other) || other.Overlaps(narrow) {
		t.Fatal("disjoint networks overlap")
	}
}

func TestLegacyCrossRefContainsChecksMembership(t *testing.T) {
	network, ok := parseIPv4Network(validationCIDR)
	if !ok {
		t.Fatal("network did not parse")
	}

	for _, address := range []string{"192.168.124.1", "192.168.124.254"} {
		if !network.Contains(netip.MustParseAddr(address)) {
			t.Errorf("%s not contained in %s", address, network)
		}
	}

	if network.Contains(netip.MustParseAddr("192.168.125.1")) {
		t.Fatalf("192.168.125.1 unexpectedly contained in %s", network)
	}
}

func TestLegacyCrossRefPrefixZeroMasksEverything(t *testing.T) {
	network, ok := parseIPv4Network("0.0.0.0/0")
	if !ok {
		t.Fatal("prefix zero did not parse")
	}

	if !network.Contains(netip.MustParseAddr("203.0.113.7")) {
		t.Fatalf("203.0.113.7 not contained in %s", network)
	}
}

func TestLegacyModIssueRenderingNamesPathObjectAndMessage(t *testing.T) {
	item := sourcedObject{
		path: "capi/cluster.yaml",
		object: map[string]any{
			"kind":     kindCluster,
			"metadata": map[string]any{"name": legacyClusterName},
		},
	}
	if got := renderIssue(item, "bad"); got != "capi/cluster.yaml: Cluster k8labs: bad" {
		t.Fatalf("renderIssue = %q", got)
	}

	kindOnly := sourcedObject{
		path:   "capi/cluster.yaml",
		object: map[string]any{"kind": kindCluster},
	}
	if got := manifestDisplayID(kindOnly.object); got != kindCluster {
		t.Fatalf("manifestDisplayID = %q, want Cluster", got)
	}
}

func TestLegacyModReportListsEveryProblem(t *testing.T) {
	source := `apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: demo
spec:
  infrastructure:
    templateRef:
      apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: HypervisorClusterTemplate
      name: first
  controlPlane:
    templateRef:
      apiVersion: controlplane.cluster.x-k8s.io/v1alpha1
      kind: HypervisorControlPlaneTemplate
      name: second
`
	path := writeLegacyManifest(t, "class.yaml", source)
	err := CheckReferences([]string{path})

	var issues ManifestError
	if !errors.As(err, &issues) || len(issues) != 2 {
		t.Fatalf("issues = %#v, err = %v", issues, err)
	}

	for _, part := range []string{
		`HypervisorClusterTemplate "first"`,
		`HypervisorControlPlaneTemplate "second"`,
	} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}

	if !strings.Contains(err.Error(), "; ") {
		t.Fatalf("combined error %q does not join problems", err)
	}
}

func TestLegacyModMissingFileIsIOError(t *testing.T) {
	missing := "/nonexistent/cluster.yaml"
	if _, err := ParseManifests([]string{missing}); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("ParseManifests error = %v", err)
	}

	if err := CheckSchemas([]string{missing}); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("CheckSchemas error = %v", err)
	}

	if err := CheckReferences([]string{missing}); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("CheckReferences error = %v", err)
	}
}
