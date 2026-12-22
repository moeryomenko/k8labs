package validation

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/config"
)

func lookup(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		item, ok := v.(map[string]any)
		if !ok {
			return nil
		}

		v = item[k]
	}

	return v
}

func integer(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		if x >= 0 {
			return x, true
		}
	case uint64:
		if x <= uint64(^uint(0)>>1) {
			return int(x), true
		}
	}

	return 0, false
}

type sourcedObject struct {
	object map[string]any
	path   string
}

func loadSourcedObjects(paths []string) ([]sourcedObject, error) {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return nil, err
	}

	if len(parsed.problems) != 0 {
		return nil, parsed.problems
	}

	objects := make([]sourcedObject, 0, len(parsed.manifests))
	for _, manifest := range parsed.manifests {
		objects = append(objects, sourcedObject{object: manifest.value, path: manifest.path})
	}

	return objects, nil
}

func loadObjects(paths []string) ([]map[string]any, error) {
	sourced, err := loadSourcedObjects(paths)
	if err != nil {
		return nil, err
	}

	objects := make([]map[string]any, 0, len(sourced))
	for _, item := range sourced {
		objects = append(objects, item.object)
	}

	return objects, nil
}

// CheckSchemas validates required fields of the supported CAPI object kinds.
func CheckSchemas(paths []string) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	issues := append(ManifestError{}, parsed.problems...)
	for _, manifest := range parsed.manifests {
		issues = append(issues, schemaIssues(manifest)...)
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

// CheckManifestTopology checks relationships within a manifest set even when
// no configuration is available for cross-checking it.
func CheckManifestTopology(paths []string) error {
	return CheckSelectedManifestTopology(paths, "")
}

// CheckSelectedManifestTopology limits cluster topology checks to the
// configured cluster when expected is nonempty.
func CheckSelectedManifestTopology(paths []string, expected string) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	issues := append(ManifestError{}, parsed.problems...)
	issues = append(issues, topologyIssues(parsed.manifests, expected)...)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func issueFor(m manifestDocument, message string) string {
	return formatIssue(m.path, m.displayID(), message)
}

func topologyIssues(manifests []manifestDocument, expected string) ManifestError {
	var classes, clusters []manifestDocument

	for _, manifest := range manifests {
		switch manifest.kind() {
		case kindClusterClass:
			classes = append(classes, manifest)
		case kindCluster:
			clusters = append(clusters, manifest)
		}
	}

	if len(clusters) == 0 {
		return nil
	}

	var issues ManifestError

	if expected != "" && !hasNamedCluster(clusters, expected) {
		issues = append(issues, expectedClusterIssue(clusters, expected))
	}

	for _, cluster := range clusters {
		if expected != "" && cluster.name() != expected {
			continue
		}

		issues = append(issues, clusterTopologyIssues(cluster, classes)...)
	}

	return issues
}

func hasNamedCluster(clusters []manifestDocument, expected string) bool {
	for _, cluster := range clusters {
		if cluster.name() == expected {
			return true
		}
	}

	return false
}

func expectedClusterIssue(clusters []manifestDocument, expected string) string {
	names := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		names = append(names, fmt.Sprintf("%q", cluster.name()))
	}

	return issueFor(clusters[0], fmt.Sprintf(
		"the configuration expects Cluster %q but the manifest set declares [%s]",
		expected,
		strings.Join(names, ", "),
	))
}

func clusterTopologyIssues(cluster manifestDocument, classes []manifestDocument) ManifestError {
	className, ok := cluster.lookup("spec.topology.classRef.name").(string)
	if !ok {
		return nil
	}

	name := cluster.name()
	if len(classes) == 0 {
		return ManifestError{issueFor(cluster, fmt.Sprintf(
			"spec.topology.classRef names ClusterClass %q but no ClusterClass is declared in this manifest set; pass the manifest that declares it",
			className,
		))}
	}

	class := findClass(classes, className)
	if class == nil {
		return ManifestError{issueFor(cluster, fmt.Sprintf(
			"spec.topology.classRef names ClusterClass %q, which is not declared here (declared: %s)",
			className,
			strings.Join(classNames(classes), ", "),
		))}
	}

	var issues ManifestError
	if message := clusterNamespaceIssue(cluster, *class, name, className); message != "" {
		issues = append(issues, issueFor(cluster, message))
	}

	if message := clusterLabelIssue(cluster, name); message != "" {
		issues = append(issues, issueFor(cluster, message))
	}

	issues = append(issues, clusterWorkerIssues(cluster, *class, name, className)...)

	return issues
}

func findClass(classes []manifestDocument, name string) *manifestDocument {
	for index := range classes {
		if classes[index].name() == name {
			return &classes[index]
		}
	}

	return nil
}

func classNames(classes []manifestDocument) []string {
	names := make([]string, 0, len(classes))
	for _, class := range classes {
		names = append(names, class.name())
	}

	return names
}

func clusterNamespaceIssue(
	cluster, class manifestDocument,
	name, className string,
) string {
	clusterNS, hasClusterNS := cluster.namespace()
	classNS, hasClassNS := class.namespace()

	if hasClusterNS == hasClassNS && clusterNS == classNS {
		return ""
	}

	renderedClusterNS := clusterNS
	if !hasClusterNS {
		renderedClusterNS = "<none>"
	}

	renderedClassNS := classNS
	if !hasClassNS {
		renderedClassNS = "<none>"
	}

	return fmt.Sprintf(
		"Cluster %s lives in namespace %q but ClusterClass %s lives in namespace %q; a topology can only reference a ClusterClass in its own namespace",
		name,
		renderedClusterNS,
		className,
		renderedClassNS,
	)
}

func clusterLabelIssue(cluster manifestDocument, name string) string {
	label, present := cluster.clusterNameLabel()
	if !present {
		return fmt.Sprintf(
			"metadata.labels must set cluster.x-k8s.io/cluster-name to %q",
			name,
		)
	}

	if label == name {
		return ""
	}

	return fmt.Sprintf(
		"metadata.labels holds cluster.x-k8s.io/cluster-name %q, which does not match the Cluster name %q; ClusterResourceSet selectors would target a different cluster",
		label,
		name,
	)
}

func clusterWorkerIssues(
	cluster, class manifestDocument,
	name, className string,
) ManifestError {
	available := availableWorkerClasses(class)

	availableNames := make([]string, 0, len(available))
	for workerClass := range available {
		availableNames = append(availableNames, workerClass)
	}

	sort.Strings(availableNames)

	deployments, _ := cluster.lookup("spec.topology.workers.machineDeployments").([]any)
	seen := map[string]bool{}

	var issues ManifestError

	for index, deployment := range deployments {
		mapping, _ := deployment.(map[string]any)

		deploymentName, ok := mapping[nameKey].(string)
		if !ok {
			deploymentName = "<unnamed>"
		}

		if seen[deploymentName] {
			issues = append(issues, issueFor(cluster, fmt.Sprintf(
				"spec.topology.workers.machineDeployments[%d].name %q is declared twice",
				index,
				deploymentName,
			)))
		}

		seen[deploymentName] = true

		deploymentClass, ok := mapping["class"].(string)
		if !ok || available[deploymentClass] {
			continue
		}

		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"spec.topology.workers.machineDeployments[%d].class %q is not declared by ClusterClass %s (classes: %s)",
			index,
			deploymentClass,
			className,
			strings.Join(availableNames, ", "),
		)))
	}

	return issues
}

func availableWorkerClasses(class manifestDocument) map[string]bool {
	available := map[string]bool{}

	deployments, _ := class.lookup("spec.workers.machineDeployments").([]any)
	for _, value := range deployments {
		mapping, _ := value.(map[string]any)
		if workerClass, ok := mapping["class"].(string); ok {
			available[workerClass] = true
		}
	}

	return available
}

// CheckTopology validates core CAPI topology and selected configuration fields.
// This is one layer; callers must not treat it as full schema validation.
func CheckTopology(paths []string, name string, cl config.Cluster, lock []byte) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	pinned, err := loadPinnedKubernetesVersion(lock)
	if err != nil {
		return err
	}

	if pinned == "" {
		return fmt.Errorf("lock kubernetes.version missing")
	}

	issues := append(ManifestError{}, parsed.problems...)

	cluster := firstManifestKind(parsed.manifests, kindCluster)
	if cluster != nil {
		issues = append(issues, clusterConfigIssues(*cluster, name, cl, pinned)...)
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func firstManifestKind(manifests []manifestDocument, wanted string) *manifestDocument {
	for index := range manifests {
		if manifests[index].kind() == wanted {
			return &manifests[index]
		}
	}

	return nil
}

func clusterConfigIssues(
	cluster manifestDocument,
	configKey string,
	cl config.Cluster,
	pinned string,
) ManifestError {
	var issues ManifestError

	if namespace, present := cluster.namespace(); present && namespace != cl.Namespace {
		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"metadata.namespace %q does not match clusters.%s.namespace %q",
			namespace,
			configKey,
			cl.Namespace,
		)))
	}

	expectedName := configKey
	if cl.CAPIName != "" {
		expectedName = cl.CAPIName
	}

	if name := cluster.name(); name != expectedName {
		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"Cluster name %q does not match clusters.%s (capi_name) %q",
			name,
			configKey,
			expectedName,
		)))
	}

	issues = append(issues, clusterVersionIssues(cluster, configKey, cl, pinned)...)
	issues = append(issues, clusterReplicaIssues(cluster, configKey, cl)...)

	return issues
}

func clusterVersionIssues(
	cluster manifestDocument,
	configKey string,
	cl config.Cluster,
	pinned string,
) ManifestError {
	version, ok := cluster.lookup("spec.topology.version").(string)
	if !ok {
		return nil
	}

	var issues ManifestError

	if version != pinned {
		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"spec.topology.version is %q but versions.lock.yaml pins kubernetes.version %s",
			version,
			pinned,
		)))
	}

	if version != cl.KubernetesVersion {
		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"spec.topology.version is %q but clusters.%s.kubernetes_version is %q",
			version,
			configKey,
			cl.KubernetesVersion,
		)))
	}

	return issues
}

func clusterReplicaIssues(
	cluster manifestDocument,
	configKey string,
	cl config.Cluster,
) ManifestError {
	var issues ManifestError

	if replicas, ok := integer(cluster.lookup("spec.topology.controlPlane.replicas")); ok &&
		replicas != 1 {
		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"spec.topology.controlPlane.replicas is %d but clusters.%s.control_plane.count is 1",
			replicas,
			configKey,
		)))
	}

	issues = append(issues, workerReplicaIssues(cluster, configKey, cl.Workers)...)

	return issues
}

func workerReplicaIssues(
	cluster manifestDocument,
	configKey string,
	workers []config.Worker,
) ManifestError {
	declared := declaredMachineDeployments(cluster)
	if len(declared) == 0 && len(workers) == 0 {
		return nil
	}

	names := make([]string, 0, len(declared))
	for name := range declared {
		names = append(names, name)
	}

	sort.Strings(names)

	configured := map[string]bool{}
	for _, worker := range workers {
		configured[worker.Name] = true
	}

	var issues ManifestError

	for _, name := range names {
		issues = append(issues, declaredReplicaIssues(cluster, configKey, workers, name, declared[name])...)
	}

	issues = append(issues, missingDeploymentIssues(cluster, configKey, workers, declared)...)
	issues = append(issues, replicaTotalIssues(cluster, configKey, workers, declared, names, configured)...)

	return issues
}

func declaredReplicaIssues(
	cluster manifestDocument,
	configKey string,
	workers []config.Worker,
	name string,
	replicas int,
) ManifestError {
	var worker *config.Worker

	for index := range workers {
		if workers[index].Name == name {
			worker = &workers[index]
			break
		}
	}

	if worker == nil {
		return ManifestError{issueFor(cluster, fmt.Sprintf(
			"spec.topology.workers.machineDeployments declares %q, which clusters.%s.workers does not define",
			name,
			configKey,
		))}
	}

	if int64(replicas) != int64(worker.Replicas) {
		return ManifestError{issueFor(cluster, fmt.Sprintf(
			"MachineDeployment %s declares %d replica(s) but clusters.%s.workers[%s].replicas is %d",
			name,
			replicas,
			configKey,
			name,
			worker.Replicas,
		))}
	}

	return nil
}

func missingDeploymentIssues(
	cluster manifestDocument,
	configKey string,
	workers []config.Worker,
	declared map[string]int,
) ManifestError {
	var issues ManifestError

	for _, worker := range workers {
		if _, exists := declared[worker.Name]; exists {
			continue
		}

		issues = append(issues, issueFor(cluster, fmt.Sprintf(
			"clusters.%s.workers[%s] has no MachineDeployment named %q in spec.topology.workers.machineDeployments",
			configKey,
			worker.Name,
			worker.Name,
		)))
	}

	return issues
}

func replicaTotalIssues(
	cluster manifestDocument,
	configKey string,
	workers []config.Worker,
	declared map[string]int,
	names []string,
	configured map[string]bool,
) ManifestError {
	for _, name := range names {
		if !configured[name] {
			return nil
		}
	}

	var total int64
	for _, replicas := range declared {
		total += int64(replicas)
	}

	var expected int64
	for _, worker := range workers {
		expected += int64(worker.Replicas)
	}

	if total == expected {
		return nil
	}

	return ManifestError{issueFor(cluster, fmt.Sprintf(
		"spec.topology.workers.machineDeployments sums to %d replica(s) but clusters.%s.workers sums to %d",
		total,
		configKey,
		expected,
	))}
}

func declaredMachineDeployments(cluster manifestDocument) map[string]int {
	declared := map[string]int{}

	deployments, _ := cluster.lookup("spec.topology.workers.machineDeployments").([]any)
	for _, value := range deployments {
		mapping, ok := value.(map[string]any)
		if !ok {
			continue
		}

		name, nameOK := mapping[nameKey].(string)

		replicas, replicasOK := integer(mapping["replicas"])
		if nameOK && replicasOK {
			declared[name] = replicas
		}
	}

	return declared
}

type templateFacts struct {
	cl            *config.Cluster
	configKey     string
	baseImage     string
	pinnedVersion string
}

type templateObjects struct {
	class            *manifestDocument
	clusterTemplate  *manifestDocument
	machineTemplates map[string]manifestDocument
}

func buildTemplateObjects(manifests []manifestDocument) templateObjects {
	objects := templateObjects{machineTemplates: map[string]manifestDocument{}}

	for index := range manifests {
		manifest := &manifests[index]
		switch manifest.kind() {
		case kindClusterClass:
			if objects.class == nil {
				objects.class = manifest
			}
		case kindHypervisorClusterTemplate:
			if objects.clusterTemplate == nil {
				objects.clusterTemplate = manifest
			}
		case "HypervisorMachineTemplate":
			objects.machineTemplates[manifest.name()] = *manifest
		}
	}

	return objects
}

// CheckTemplates checks the selected ClusterClass's network, image and machine
// template values against the configured cluster and lock.
func CheckTemplates(
	paths []string,
	name string,
	cl config.Cluster,
	baseImage string,
	lock []byte,
) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	pinned, err := loadPinnedKubernetesVersion(lock)
	if err != nil {
		return err
	}

	facts := templateFacts{
		cl:            &cl,
		configKey:     name,
		baseImage:     baseImage,
		pinnedVersion: pinned,
	}

	issues := append(ManifestError{}, parsed.problems...)
	issues = append(issues, templateIssues(buildTemplateObjects(parsed.manifests), facts)...)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func templateIssues(objects templateObjects, facts templateFacts) ManifestError {
	var issues ManifestError

	if objects.clusterTemplate != nil {
		issues = append(issues, clusterTemplateIssues(*objects.clusterTemplate, facts)...)
	}

	issues = append(issues, controlPlaneMachineIssues(objects, facts)...)

	if workerTemplate := firstWorkerTemplate(objects.class); workerTemplate != "" {
		if template, ok := objects.machineTemplates[workerTemplate]; ok {
			for _, worker := range facts.cl.Workers {
				issues = append(issues, machineShapeIssues(
					template,
					fmt.Sprintf("clusters.%s.workers[%s]", facts.configKey, worker.Name),
					worker.Machine,
				)...)
			}
		}
	}

	return issues
}

func controlPlaneMachineIssues(objects templateObjects, facts templateFacts) ManifestError {
	if objects.class == nil {
		return nil
	}

	name, _ := objects.class.lookup(
		"spec.controlPlane.machineInfrastructure.templateRef.name",
	).(string)

	template, ok := objects.machineTemplates[name]
	if name == "" || !ok {
		return nil
	}

	return machineShapeIssues(
		template,
		"clusters."+facts.configKey+".control_plane",
		facts.cl.ControlPlane,
	)
}

func firstWorkerTemplate(class *manifestDocument) string {
	if class == nil {
		return ""
	}

	deployments, _ := class.lookup("spec.workers.machineDeployments").([]any)
	if len(deployments) == 0 {
		return ""
	}

	first, _ := deployments[0].(map[string]any)
	name, _ := lookup(first, infrastructureRole, fieldTemplateRef, nameKey).(string)

	return name
}

func loadPinnedKubernetesVersion(lock []byte) (string, error) {
	var pinned struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err := yaml.Unmarshal(lock, &pinned); err != nil {
		return "", err
	}

	return pinned.Kubernetes.Version, nil
}

func clusterTemplateIssues(template manifestDocument, facts templateFacts) ManifestError {
	issues := append(ManifestError{}, templateImageIssues(template, facts)...)
	issues = append(issues, templateNetworkIssues(template, facts)...)

	return issues
}

func templateImageIssues(template manifestDocument, facts templateFacts) ManifestError {
	base := legacyFileName(facts.baseImage)
	images, _ := template.lookup("spec.template.spec.images").([]any)

	var issues ManifestError

	for index, value := range images {
		image, _ := value.(map[string]any)

		if path, ok := image["path"].(string); ok && facts.baseImage != "" && base != "" {
			imageName := legacyFileName(path)
			if imageName != base {
				issues = append(issues, issueFor(template, fmt.Sprintf(
					"spec.template.spec.images[%d].path is %q, whose base name %q does not match global.base_image %q",
					index,
					path,
					imageName,
					facts.baseImage,
				)))
			}
		}

		if version, ok := image["version"].(string); ok && version != facts.pinnedVersion {
			issues = append(issues, issueFor(template, fmt.Sprintf(
				"spec.template.spec.images[%d].version is %q but versions.lock.yaml pins kubernetes.version %s",
				index,
				version,
				facts.pinnedVersion,
			)))
		}
	}

	return issues
}

func legacyFileName(value string) string {
	if value == "" {
		return ""
	}

	var components []string

	for component := range strings.SplitSeq(value, "/") {
		if component == "" || component == "." {
			continue
		}

		components = append(components, component)
	}

	if len(components) == 0 {
		return ""
	}

	last := components[len(components)-1]
	if last == ".." {
		return ""
	}

	return last
}

func templateNetworkIssues(template manifestDocument, facts templateFacts) ManifestError {
	cidr, ok := template.lookup("spec.template.spec.network.cidr").(string)
	if !ok {
		return nil
	}

	network, ok := parseIPv4Network(cidr)
	if !ok {
		return ManifestError{issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.cidr is %q, which is not a network address with a prefix such as 192.168.124.0/24",
			cidr,
		))}
	}

	issues := make(ManifestError, 0, 5)
	issues = append(issues, templateNetworkCIDRIssues(template, facts, cidr, network)...)
	issues = append(issues, templateGatewayIssues(template, facts, cidr, network)...)
	issues = append(issues, templateDNSIssues(template, facts, cidr, network)...)
	issues = append(issues, templateNetworkScalarIssues(template, facts)...)

	return issues
}

func templateNetworkCIDRIssues(
	template manifestDocument,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
) ManifestError {
	if cidr == facts.cl.Network.CIDR {
		return nil
	}

	var issues ManifestError

	if configured, ok := parseIPv4Network(facts.cl.Network.CIDR); ok && network.Overlaps(configured) {
		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.cidr %s overlaps clusters.%s.network.cidr %s",
			cidr,
			facts.configKey,
			facts.cl.Network.CIDR,
		)))
	}

	issues = append(issues, issueFor(template, fmt.Sprintf(
		"spec.template.spec.network.cidr is %q but clusters.%s.network.cidr is %q",
		cidr,
		facts.configKey,
		facts.cl.Network.CIDR,
	)))

	return issues
}

func templateGatewayIssues(
	template manifestDocument,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
) ManifestError {
	raw, ok := template.lookup("spec.template.spec.network.gateway").(string)
	if !ok {
		return nil
	}

	gateway, ok := parseIPv4Address(raw)
	if !ok {
		return nil
	}

	var issues ManifestError

	if !network.Contains(gateway) {
		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.gateway %s is outside spec.template.spec.network.cidr %s",
			gateway,
			cidr,
		)))
	}

	if gateway.String() != facts.cl.Network.Gateway {
		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.gateway is %s but clusters.%s.network.gateway is %s",
			gateway,
			facts.configKey,
			facts.cl.Network.Gateway,
		)))
	}

	return issues
}

func templateDNSIssues(
	template manifestDocument,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
) ManifestError {
	raw, ok := template.lookup("spec.template.spec.network.dnsIP").(string)
	if !ok {
		return nil
	}

	dns, ok := parseIPv4Address(raw)
	if !ok {
		return nil
	}

	var issues ManifestError

	if !network.Contains(dns) {
		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.dnsIP %s is outside spec.template.spec.network.cidr %s",
			dns,
			cidr,
		)))
	}

	if message := templateDNSGatewayIssue(template, dns); message != "" {
		issues = append(issues, issueFor(template, message))
	}

	if dns.String() != facts.cl.Network.DNS {
		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.dnsIP is %s but clusters.%s.network.dns is %s",
			dns,
			facts.configKey,
			facts.cl.Network.DNS,
		)))
	}

	return issues
}

func templateDNSGatewayIssue(template manifestDocument, dns netip.Addr) string {
	gatewayRaw, _ := template.lookup("spec.template.spec.network.gateway").(string)

	gateway, hasGateway := parseIPv4Address(gatewayRaw)
	if hasGateway && dns == gateway {
		return ""
	}

	rendered := "<missing>"
	if hasGateway {
		rendered = gateway.String()
	}

	return fmt.Sprintf(
		"spec.template.spec.network.dnsIP is %s but spec.template.spec.network.gateway is %s",
		dns,
		rendered,
	)
}

func templateNetworkScalarIssues(template manifestDocument, facts templateFacts) ManifestError {
	var issues ManifestError

	for _, field := range []struct{ key, want string }{
		{"bridgeName", facts.cl.Network.BridgeName},
		{"natTable", facts.cl.Network.NATTable},
	} {
		actual, ok := template.lookup("spec.template.spec.network." + field.key).(string)
		if !ok || actual == field.want {
			continue
		}

		issues = append(issues, issueFor(template, fmt.Sprintf(
			"spec.template.spec.network.%s is %q but clusters.%s.network configures %q",
			field.key,
			actual,
			facts.configKey,
			field.want,
		)))
	}

	return issues
}

func parseIPv4Network(value string) (netip.Prefix, bool) {
	addressText, prefixText, found := strings.Cut(value, "/")
	if !found {
		return netip.Prefix{}, false
	}

	address, err := netip.ParseAddr(strings.TrimSpace(addressText))
	if err != nil || !address.Is4() {
		return netip.Prefix{}, false
	}

	bits, ok := parseIPv4PrefixLength(strings.TrimSpace(prefixText))
	if !ok || bits > 32 {
		return netip.Prefix{}, false
	}

	prefix := netip.PrefixFrom(address, bits)
	if address != prefix.Masked().Addr() {
		return netip.Prefix{}, false
	}

	return prefix, true
}

func parseIPv4PrefixLength(value string) (int, bool) {
	value = strings.TrimPrefix(value, "+")

	if value == "" {
		return 0, false
	}

	bits := 0

	for _, character := range value {
		if character < '0' || character > '9' {
			return 0, false
		}

		bits = bits*10 + int(character-'0')
		if bits > 255 {
			return 0, false
		}
	}

	return bits, true
}

func parseIPv4Address(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(value)
	if err != nil || !address.Is4() {
		return netip.Addr{}, false
	}

	return address, true
}

func machineShapeIssues(
	template manifestDocument,
	configuredAt string,
	want config.Machine,
) ManifestError {
	var issues ManifestError

	for _, field := range []struct {
		key  string
		want uint64
	}{
		{"cpu", uint64(want.CPU)},
		{"ram", want.RAM},
		{"disk", want.Disk},
	} {
		actual, ok := integer(template.lookup("spec.template.spec." + field.key))

		rendered := "missing"
		if ok {
			rendered = fmt.Sprintf("%d", actual)
		}

		if !ok || actual < 0 || uint64(actual) != field.want {
			issues = append(issues, issueFor(template, fmt.Sprintf(
				"spec.template.spec.%s is %s but %s configures %s %d",
				field.key,
				rendered,
				configuredAt,
				field.key,
				field.want,
			)))
		}
	}

	return issues
}

// CheckAddons validates ClusterResourceSet selectors and, when addonDir is
// supplied, requires referenced Secrets to exist in the manifest set or there.
func CheckAddons(paths []string, addonDir string) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	issues := append(ManifestError{}, parsed.problems...)
	issues = append(issues, addonIssues(parsed.manifests, addonDir)...)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func addonIssues(manifests []manifestDocument, addonDir string) ManifestError {
	var clusters, sets []manifestDocument

	for _, manifest := range manifests {
		switch manifest.kind() {
		case kindCluster:
			clusters = append(clusters, manifest)
		case "ClusterResourceSet":
			sets = append(sets, manifest)
		}
	}

	if len(sets) == 0 {
		return nil
	}

	if len(clusters) == 0 {
		if addonDir == "" {
			return nil
		}

		return ManifestError{issueFor(
			sets[0],
			"a ClusterResourceSet is declared but no Cluster is in this manifest set to satisfy its clusterSelector; pass the manifest that declares the Cluster",
		)}
	}

	secrets := declaredSecretNames(manifests)

	if addonDir != "" {
		for name := range secretNamesOnDisk(addonDir) {
			secrets[name] = true
		}
	}

	var issues ManifestError

	for _, set := range sets {
		issues = append(issues, addonSelectorIssues(set, clusters)...)
		issues = append(issues, addonSecretIssues(set, secrets, addonDir)...)
	}

	return issues
}

func declaredSecretNames(manifests []manifestDocument) map[string]bool {
	secrets := map[string]bool{}

	for _, manifest := range manifests {
		if manifest.kind() == kindSecret {
			secrets[manifest.name()] = true
		}
	}

	return secrets
}

func addonSelectorIssues(
	set manifestDocument,
	clusters []manifestDocument,
) ManifestError {
	labels, _ := set.lookup("spec.clusterSelector.matchLabels").(map[string]any)

	for _, cluster := range clusters {
		if selectorMatchesCluster(labels, cluster) {
			return nil
		}
	}

	available := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		label, present := cluster.clusterNameLabel()
		if !present {
			label = "no cluster-name label"
		}

		available = append(available, fmt.Sprintf("%s(%s)", cluster.name(), label))
	}

	return ManifestError{issueFor(set, fmt.Sprintf(
		"spec.clusterSelector selects [%s] but no Cluster in this manifest set carries those labels (clusters: %s)",
		formatSelectorLabels(labels, set.mappingOrder("spec.clusterSelector.matchLabels")),
		strings.Join(available, ", "),
	))}
}

func selectorMatchesCluster(selector map[string]any, cluster manifestDocument) bool {
	labels := cluster.labels()

	for key, value := range selector {
		expected, isString := value.(string)
		if !isString || labels[key] != expected {
			return false
		}
	}

	return true
}

func formatSelectorLabels(labels map[string]any, order []string) string {
	keys := orderedLabelKeys(labels, order)
	parts := make([]string, 0, len(keys))

	for _, key := range keys {
		value, _ := labels[key].(string)
		parts = append(parts, fmt.Sprintf("%s=%s", key, value))
	}

	return strings.Join(parts, ", ")
}

func orderedLabelKeys(labels map[string]any, order []string) []string {
	if len(order) == 0 {
		keys := make([]string, 0, len(labels))
		for key := range labels {
			keys = append(keys, key)
		}

		sort.Strings(keys)

		return keys
	}

	keys := make([]string, 0, len(labels))
	seen := map[string]bool{}

	for _, key := range order {
		if _, exists := labels[key]; !exists || seen[key] {
			continue
		}

		seen[key] = true
		keys = append(keys, key)
	}

	for key := range labels {
		if seen[key] {
			continue
		}

		keys = append(keys, key)
	}

	return keys
}

func addonSecretIssues(
	set manifestDocument,
	secrets map[string]bool,
	addonDir string,
) ManifestError {
	if addonDir == "" {
		return nil
	}

	resources, _ := set.lookup("spec.resources").([]any)

	var issues ManifestError

	for _, value := range resources {
		resource, _ := value.(map[string]any)
		kind, _ := resource[fieldKind].(string)

		name, ok := resource[nameKey].(string)
		if kind != kindSecret || !ok || secrets[name] {
			continue
		}

		issues = append(issues, issueFor(set, fmt.Sprintf(
			"spec.resources references Secret %s, which is neither declared in this manifest set nor defined by any Secret in %s; the Secret must exist before the ClusterResourceSet is applied",
			name,
			addonDir,
		)))
	}

	return issues
}

func secretNamesOnDisk(directory string) map[string]bool {
	names := map[string]bool{}

	var paths []string
	collectYAMLFiles(directory, &paths)
	sort.Strings(paths)

	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		documents, problems := parseFileDocuments(path, raw)
		if len(problems) != 0 && len(documents) == 0 {
			continue
		}

		for _, document := range documents {
			if document.kind() == kindSecret {
				names[document.name()] = true
			}
		}
	}

	return names
}

func collectYAMLFiles(directory string, paths *[]string) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}

	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())

		info, err := os.Stat(path)
		if err != nil {
			continue
		}

		if info.IsDir() {
			collectYAMLFiles(path, paths)
			continue
		}

		ext := filepath.Ext(entry.Name())
		if info.Mode().IsRegular() && (ext == ".yaml" || ext == ".yml") {
			*paths = append(*paths, path)
		}
	}
}

// CheckImageFiles verifies explicitly referenced image files without writes.
func CheckImageFiles(paths []string, imageRoot string) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	issues := append(ManifestError{}, parsed.problems...)
	issues = append(issues, imageIssues(parsed.manifests, imageRoot)...)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func imageIssues(manifests []manifestDocument, imageRoot string) ManifestError {
	var issues ManifestError

	for _, manifest := range manifests {
		if manifest.kind() != kindHypervisorClusterTemplate {
			continue
		}

		images, _ := manifest.lookup("spec.template.spec.images").([]any)
		for index, value := range images {
			mapping, _ := value.(map[string]any)

			path, ok := mapping["path"].(string)
			if !ok {
				continue
			}

			if imageExists(imageRoot, path) {
				continue
			}

			issues = append(issues, issueFor(manifest, fmt.Sprintf(
				"spec.template.spec.images[%d].path %q does not exist on this host; run `k8labs image build` or point global.base_image at an existing image",
				index,
				path,
			)))
		}
	}

	return issues
}

func imageExists(imageRoot, path string) bool {
	if path == "" {
		return false
	}

	if filepath.IsAbs(path) && isRegularFile(path) {
		return true
	}

	name := legacyFileName(path)
	if name == "" || imageRoot == "" {
		return false
	}

	return isRegularFile(filepath.Join(imageRoot, name))
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

type ManifestError []string

func (issues ManifestError) Error() string { return strings.Join(issues, "; ") }

// ValidateOptions selects the configuration-aware layers of the validator.
type ValidateOptions struct {
	Cluster   *config.Cluster
	ConfigKey string
	Lock      []byte
	BaseImage string
	Expected  string
	AddonDir  string
	Deep      bool
	ImageRoot string
}

// ValidateManifests runs every validation layer in legacy report order.
func ValidateManifests(
	paths []string,
	options ValidateOptions,
) (int, ManifestError, error) {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return 0, nil, err
	}

	problems := append(ManifestError{}, parsed.problems...)

	for _, manifest := range parsed.manifests {
		problems = append(problems, schemaIssues(manifest)...)
	}

	references := collectManifestReferences(parsed.manifests)
	problems = append(problems, danglingReferenceIssues(parsed.manifests, references)...)
	problems = append(problems, apiVersionIssues(parsed.manifests, references)...)
	problems = append(problems, duplicateIssues(parsed.manifests)...)
	problems = append(problems, topologyIssues(parsed.manifests, options.Expected)...)
	problems = append(problems, addonIssues(parsed.manifests, options.AddonDir)...)

	if options.Cluster != nil {
		problems, err = appendConfiguredIssues(problems, parsed.manifests, options)
		if err != nil {
			return 0, nil, err
		}
	}

	if options.Deep {
		problems = append(problems, imageIssues(parsed.manifests, options.ImageRoot)...)
	}

	return len(parsed.manifests), problems, nil
}

func appendConfiguredIssues(
	problems ManifestError,
	manifests []manifestDocument,
	options ValidateOptions,
) (ManifestError, error) {
	pinned, err := loadPinnedKubernetesVersion(options.Lock)
	if err != nil {
		return nil, err
	}

	facts := templateFacts{
		cl:            options.Cluster,
		configKey:     options.ConfigKey,
		baseImage:     options.BaseImage,
		pinnedVersion: pinned,
	}

	if cluster := firstManifestKind(manifests, kindCluster); cluster != nil {
		problems = append(problems, clusterConfigIssues(
			*cluster,
			options.ConfigKey,
			*options.Cluster,
			pinned,
		)...)
	}

	problems = append(problems, templateIssues(buildTemplateObjects(manifests), facts)...)

	return problems, nil
}
