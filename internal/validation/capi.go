package validation

import (
	"errors"
	"fmt"
	"io"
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
func nonempty(v any) bool { s, ok := v.(string); return ok && strings.TrimSpace(s) != "" }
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
	var objs []sourcedObject

	for _, p := range uniqueManifestPaths(paths) {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}

		d := yaml.NewDecoder(f)

		for {
			var m map[string]any

			err = d.Decode(&m)
			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				_ = f.Close()
				return nil, err
			}

			if len(m) > 0 {
				objs = append(objs, sourcedObject{object: m, path: p})
			}
		}

		if err := f.Close(); err != nil {
			return nil, err
		}
	}

	return objs, nil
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

// CheckManifestTopology checks relationships within a manifest set even when
// no configuration is available for cross-checking it.
func CheckManifestTopology(paths []string) error {
	return CheckSelectedManifestTopology(paths, "")
}

// CheckSelectedManifestTopology limits cluster topology checks to the
// configured cluster when expected is nonempty.
func CheckSelectedManifestTopology(paths []string, expected string) error {
	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}

	classes := indexClusterClasses(objects)

	var issues ManifestError
	if issue := expectedClusterIssue(objects, expected); issue != "" {
		issues = append(issues, issue)
	}

	for _, item := range objects {
		if err := checkClusterTopology(item, classes, expected, &issues); err != nil {
			return err
		}
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func expectedClusterIssue(objects []sourcedObject, expected string) string {
	if expected == "" {
		return ""
	}

	var names []string

	firstPath, firstName := "", ""

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind != kindCluster {
			continue
		}

		name, _ := lookup(item.object, "metadata", nameKey).(string)
		if name == expected {
			return ""
		}

		if firstName == "" {
			firstPath, firstName = item.path, name
		}

		names = append(names, fmt.Sprintf("%q", name))
	}

	if len(names) == 0 {
		return ""
	}

	return fmt.Sprintf(
		"%s: Cluster %s: the configuration expects Cluster %q but the manifest set declares [%s]",
		firstPath,
		firstName,
		expected,
		strings.Join(names, ", "),
	)
}

func indexClusterClasses(objects []sourcedObject) map[string]map[string]any {
	classes := map[string]map[string]any{}

	for _, item := range objects {
		o := item.object

		kind, _ := o[fieldKind].(string)
		if kind != kindClusterClass {
			continue
		}

		name, _ := lookup(o, "metadata", nameKey).(string)
		if _, exists := classes[name]; !exists {
			classes[name] = o
		}
	}

	return classes
}

func checkClusterTopology(
	item sourcedObject,
	classes map[string]map[string]any,
	expected string,
	issues *ManifestError,
) error {
	cluster := item.object

	kind, _ := cluster[fieldKind].(string)
	if kind != kindCluster {
		return nil
	}

	name, _ := lookup(cluster, "metadata", nameKey).(string)
	if expected != "" && name != expected {
		return nil
	}

	rawClassRef := lookup(cluster, specKey, "topology", "classRef", nameKey)

	className, ok := rawClassRef.(string)
	if !ok {
		return nil
	}

	if len(classes) == 0 {
		*issues = append(*issues, fmt.Sprintf(
			"%s: Cluster %s: spec.topology.classRef names ClusterClass %q but no ClusterClass is declared in this manifest set; pass the manifest that declares it",
			item.path,
			name,
			className,
		))

		return nil
	}

	class := classes[className]
	if class == nil {
		names := make([]string, 0, len(classes))
		for name := range classes {
			names = append(names, name)
		}

		sort.Strings(names)
		*issues = append(*issues, fmt.Sprintf(
			"%s: Cluster %s: spec.topology.classRef names ClusterClass %q, which is not declared here (declared: %s)",
			item.path,
			name,
			className,
			strings.Join(names, ", "),
		))

		return nil
	}

	checkClusterNamespace(item, cluster, class, name, className, issues)
	checkClusterLabel(item, cluster, name, issues)
	checkClusterWorkers(item, cluster, class, className, name, issues)

	return nil
}

func checkClusterNamespace(
	item sourcedObject,
	cluster, class map[string]any,
	name, className string,
	issues *ManifestError,
) {
	clusterNS, hasClusterNS := lookup(cluster, "metadata", "namespace").(string)

	classNS, hasClassNS := lookup(class, "metadata", "namespace").(string)
	if hasClusterNS == hasClassNS && clusterNS == classNS {
		return
	}

	renderedClusterNS := clusterNS
	if !hasClusterNS {
		renderedClusterNS = "<none>"
	}

	renderedClassNS := classNS
	if !hasClassNS {
		renderedClassNS = "<none>"
	}

	*issues = append(*issues, fmt.Sprintf(
		"%s: Cluster %s: Cluster %s lives in namespace %q but ClusterClass %s lives in namespace %q; a topology can only reference a ClusterClass in its own namespace",
		item.path,
		name,
		name,
		renderedClusterNS,
		className,
		renderedClassNS,
	))
}

func checkClusterLabel(
	item sourcedObject,
	cluster map[string]any,
	name string,
	issues *ManifestError,
) {
	rawLabel := lookup(cluster, "metadata", "labels", "cluster.x-k8s.io/cluster-name")

	label, hasLabel := rawLabel.(string)
	if !hasLabel {
		*issues = append(*issues, fmt.Sprintf(
			"%s: Cluster %s: metadata.labels must set cluster.x-k8s.io/cluster-name to %q",
			item.path,
			name,
			name,
		))

		return
	}

	if label == name {
		return
	}

	*issues = append(
		*issues,
		fmt.Sprintf(
			"%s: Cluster %s: metadata.labels holds cluster.x-k8s.io/cluster-name %q, which does not match the Cluster name %q; ClusterResourceSet selectors would target a different cluster",
			item.path,
			name,
			label,
			name,
		),
	)
}

func checkClusterWorkers(
	item sourcedObject,
	cluster, class map[string]any,
	className, name string,
	issues *ManifestError,
) {
	available := availableWorkerClasses(class)
	workers, _ := lookup(cluster, specKey, "topology", "workers", "machineDeployments").([]any)

	availableNames := make([]string, 0, len(available))
	for c := range available {
		availableNames = append(availableNames, c)
	}

	sort.Strings(availableNames)
	checkWorkerDeployments(item, workers, available, availableNames, className, name, issues)
}

func availableWorkerClasses(class map[string]any) map[string]bool {
	available := map[string]bool{}

	deployments, _ := lookup(class, specKey, "workers", "machineDeployments").([]any)
	for _, v := range deployments {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}

		if c, ok := m["class"].(string); ok {
			available[c] = true
		}
	}

	return available
}

func checkWorkerDeployments(
	item sourcedObject,
	workers []any,
	available map[string]bool,
	availableNames []string,
	className, name string,
	issues *ManifestError,
) {
	seen := map[string]bool{}

	for index, v := range workers {
		m, _ := v.(map[string]any)
		n, _ := m[nameKey].(string)
		c, _ := m["class"].(string)

		if seen[n] {
			*issues = append(
				*issues,
				fmt.Sprintf(
					"%s: Cluster %s: spec.topology.workers.machineDeployments[%d].name %q is declared twice",
					item.path,
					name,
					index,
					n,
				),
			)
		}

		if !available[c] {
			*issues = append(
				*issues,
				fmt.Sprintf(
					"%s: Cluster %s: spec.topology.workers.machineDeployments[%d].class %q is not declared by ClusterClass %s (classes: %s)",
					item.path,
					name,
					index,
					c,
					className,
					strings.Join(availableNames, ", "),
				),
			)
		}

		seen[n] = true
	}
}

// CheckTopology validates core CAPI topology and selected configuration fields.
// This is one layer; callers must not treat it as full schema validation.
func CheckTopology(paths []string, name string, cl config.Cluster, lock []byte) error {
	pinned, err := loadPinnedKubernetesVersion(lock)
	if err != nil {
		return err
	}

	if pinned == "" {
		return fmt.Errorf("lock kubernetes.version missing")
	}

	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}

	cluster := firstSourcedKind(objects, kindCluster)
	if cluster == nil {
		return nil
	}

	var issues ManifestError
	checkClusterAgainstConfig(cluster, name, cl, pinned, &issues)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func firstSourcedKind(objects []sourcedObject, wanted string) *sourcedObject {
	for index := range objects {
		kind, _ := objects[index].object[fieldKind].(string)
		if kind == wanted {
			return &objects[index]
		}
	}

	return nil
}

func appendIssue(item *sourcedObject, message string, issues *ManifestError) {
	*issues = append(*issues, renderIssue(*item, message))
}

func checkClusterAgainstConfig(
	cluster *sourcedObject,
	configKey string,
	cl config.Cluster,
	pinned string,
	issues *ManifestError,
) {
	object := cluster.object
	if namespace, ok := lookup(object, "metadata", "namespace").(string); ok &&
		namespace != cl.Namespace {
		appendIssue(cluster, fmt.Sprintf(
			"metadata.namespace %q does not match clusters.%s.namespace %q",
			namespace,
			configKey,
			cl.Namespace,
		), issues)
	}

	expectedName := configKey
	if cl.CAPIName != "" {
		expectedName = cl.CAPIName
	}

	if name, ok := lookup(object, "metadata", nameKey).(string); ok && name != expectedName {
		appendIssue(cluster, fmt.Sprintf(
			"Cluster name %q does not match clusters.%s (capi_name) %q",
			name,
			configKey,
			expectedName,
		), issues)
	}

	checkClusterVersions(cluster, configKey, cl, pinned, issues)
	checkControlPlaneReplicas(cluster, configKey, object, issues)
	checkWorkerReplicas(cluster, configKey, cl, issues)
}

func checkClusterVersions(
	cluster *sourcedObject,
	configKey string,
	cl config.Cluster,
	pinned string,
	issues *ManifestError,
) {
	version, ok := lookup(cluster.object, specKey, "topology", "version").(string)
	if !ok {
		return
	}

	if version != pinned {
		appendIssue(cluster, fmt.Sprintf(
			"spec.topology.version is %q but versions.lock.yaml pins kubernetes.version %s",
			version,
			pinned,
		), issues)
	}

	if version != cl.KubernetesVersion {
		appendIssue(cluster, fmt.Sprintf(
			"spec.topology.version is %q but clusters.%s.kubernetes_version is %q",
			version,
			configKey,
			cl.KubernetesVersion,
		), issues)
	}
}

func checkControlPlaneReplicas(
	cluster *sourcedObject,
	configKey string,
	object map[string]any,
	issues *ManifestError,
) {
	replicas, ok := integer(lookup(object, specKey, "topology", fieldControlPlane, "replicas"))
	if !ok || replicas == 1 {
		return
	}

	appendIssue(cluster, fmt.Sprintf(
		"spec.topology.controlPlane.replicas is %d but clusters.%s.control_plane.count is 1",
		replicas,
		configKey,
	), issues)
}

func checkWorkerReplicas(
	cluster *sourcedObject,
	configKey string,
	cl config.Cluster,
	issues *ManifestError,
) {
	declared := declaredMachineDeployments(cluster.object)
	if len(declared) == 0 && len(cl.Workers) == 0 {
		return
	}

	names := make([]string, 0, len(declared))
	for name := range declared {
		names = append(names, name)
	}

	sort.Strings(names)

	configured := configuredWorkerSet(cl.Workers)
	for _, name := range names {
		checkDeclaredReplicas(cluster, configKey, cl.Workers, name, declared[name], issues)
	}

	checkMissingDeployments(cluster, configKey, cl.Workers, declared, issues)
	checkReplicaTotals(cluster, configKey, cl.Workers, declared, names, configured, issues)
}

func configuredWorkerSet(workers []config.Worker) map[string]bool {
	configured := make(map[string]bool, len(workers))
	for _, worker := range workers {
		configured[worker.Name] = true
	}

	return configured
}

func checkDeclaredReplicas(
	cluster *sourcedObject,
	configKey string,
	workers []config.Worker,
	name string,
	replicas int,
	issues *ManifestError,
) {
	var worker *config.Worker

	for index := range workers {
		if workers[index].Name == name {
			worker = &workers[index]
			break
		}
	}

	if worker == nil {
		appendIssue(cluster, fmt.Sprintf(
			"spec.topology.workers.machineDeployments declares %q, which clusters.%s.workers does not define",
			name,
			configKey,
		), issues)

		return
	}

	if int64(replicas) != int64(worker.Replicas) {
		appendIssue(cluster, fmt.Sprintf(
			"MachineDeployment %s declares %d replica(s) but clusters.%s.workers[%s].replicas is %d",
			name,
			replicas,
			configKey,
			name,
			worker.Replicas,
		), issues)
	}
}

func checkMissingDeployments(
	cluster *sourcedObject,
	configKey string,
	workers []config.Worker,
	declared map[string]int,
	issues *ManifestError,
) {
	for _, worker := range workers {
		if _, exists := declared[worker.Name]; exists {
			continue
		}

		appendIssue(cluster, fmt.Sprintf(
			"clusters.%s.workers[%s] has no MachineDeployment named %q in spec.topology.workers.machineDeployments",
			configKey,
			worker.Name,
			worker.Name,
		), issues)
	}
}

func checkReplicaTotals(
	cluster *sourcedObject,
	configKey string,
	workers []config.Worker,
	declared map[string]int,
	names []string,
	configured map[string]bool,
	issues *ManifestError,
) {
	for _, name := range names {
		if !configured[name] {
			return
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

	if total != expected {
		appendIssue(cluster, fmt.Sprintf(
			"spec.topology.workers.machineDeployments sums to %d replica(s) but clusters.%s.workers sums to %d",
			total,
			configKey,
			expected,
		), issues)
	}
}

func declaredMachineDeployments(object map[string]any) map[string]int {
	declared := map[string]int{}

	deployments, _ := lookup(object, specKey, "topology", "workers", "machineDeployments").([]any)
	for _, value := range deployments {
		item, ok := value.(map[string]any)
		if !ok {
			continue
		}

		name, nameOK := item[nameKey].(string)

		replicas, replicasOK := integer(item["replicas"])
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

// CheckTemplates checks the selected ClusterClass's network, image and machine
// template values against the configured cluster and lock.
func CheckTemplates(paths []string, name string, cl config.Cluster, baseImage string, lock []byte) error {
	objects, err := loadSourcedObjects(paths)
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
	class := firstSourcedKind(objects, kindClusterClass)
	template := firstSourcedKind(objects, kindHypervisorClusterTemplate)

	var issues ManifestError
	if template != nil {
		checkTemplateImages(*template, facts, &issues)
		checkTemplateNetwork(*template, facts, &issues)
	}

	checkTemplateMachines(class, machineTemplateIndex(objects), facts, &issues)

	if len(issues) != 0 {
		return issues
	}

	return nil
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

func machineTemplateIndex(objects []sourcedObject) map[string]sourcedObject {
	templates := map[string]sourcedObject{}

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind != "HypervisorMachineTemplate" {
			continue
		}

		name, ok := lookup(item.object, "metadata", nameKey).(string)
		if ok {
			templates[name] = item
		}
	}

	return templates
}

func checkTemplateMachines(
	class *sourcedObject,
	templates map[string]sourcedObject,
	facts templateFacts,
	issues *ManifestError,
) {
	if class == nil {
		return
	}

	controlPlane, _ := lookup(
		class.object,
		specKey,
		fieldControlPlane,
		"machineInfrastructure",
		fieldTemplateRef,
		nameKey,
	).(string)
	if template, ok := templates[controlPlane]; ok && controlPlane != "" {
		checkMachineShape(
			template,
			"clusters."+facts.configKey+".control_plane",
			facts.cl.ControlPlane,
			issues,
		)
	}

	workerTemplate := firstWorkerTemplateName(class.object)
	if template, ok := templates[workerTemplate]; ok && workerTemplate != "" {
		for _, worker := range facts.cl.Workers {
			checkMachineShape(
				template,
				fmt.Sprintf("clusters.%s.workers[%s]", facts.configKey, worker.Name),
				worker.Machine,
				issues,
			)
		}
	}
}

func firstWorkerTemplateName(class map[string]any) string {
	deployments, _ := lookup(class, specKey, "workers", "machineDeployments").([]any)
	if len(deployments) == 0 {
		return ""
	}

	first, _ := deployments[0].(map[string]any)
	name, _ := lookup(first, infrastructureRole, fieldTemplateRef, nameKey).(string)

	return name
}

func checkMachineShape(
	template sourcedObject,
	configuredAt string,
	want config.Machine,
	issues *ManifestError,
) {
	for _, field := range []struct {
		key  string
		want uint64
	}{
		{"cpu", uint64(want.CPU)},
		{"ram", want.RAM},
		{"disk", want.Disk},
	} {
		actual, ok := integer(lookup(template.object, specKey, "template", specKey, field.key))

		rendered := "missing"
		if ok {
			rendered = fmt.Sprintf("%d", actual)
		}

		if !ok || actual < 0 || uint64(actual) != field.want {
			appendIssue(&template, fmt.Sprintf(
				"spec.template.spec.%s is %s but %s configures %s %d",
				field.key,
				rendered,
				configuredAt,
				field.key,
				field.want,
			), issues)
		}
	}
}

func checkTemplateImages(template sourcedObject, facts templateFacts, issues *ManifestError) {
	base := legacyFileName(facts.baseImage)

	images, _ := lookup(template.object, specKey, "template", specKey, "images").([]any)
	for index, value := range images {
		image, _ := value.(map[string]any)
		if path, ok := image["path"].(string); ok && facts.baseImage != "" && base != "" {
			imageName := legacyFileName(path)
			if imageName != base {
				appendIssue(&template, fmt.Sprintf(
					"spec.template.spec.images[%d].path is %q, whose base name %q does not match global.base_image %q",
					index,
					path,
					imageName,
					facts.baseImage,
				), issues)
			}
		}

		if version, ok := image["version"].(string); ok && version != facts.pinnedVersion {
			appendIssue(&template, fmt.Sprintf(
				"spec.template.spec.images[%d].version is %q but versions.lock.yaml pins kubernetes.version %s",
				index,
				version,
				facts.pinnedVersion,
			), issues)
		}
	}
}

func legacyFileName(value string) string {
	if value == "" {
		return ""
	}

	trimmed := strings.TrimRight(value, "/")
	if trimmed == "" {
		return ""
	}

	index := strings.LastIndex(trimmed, "/")

	name := trimmed[index+1:]
	if name == "." || name == ".." {
		return ""
	}

	return name
}

func checkTemplateNetwork(template sourcedObject, facts templateFacts, issues *ManifestError) {
	cidr, ok := lookup(template.object, specKey, "template", specKey, "network", "cidr").(string)
	if !ok {
		return
	}

	manifestNetwork, ok := parseIPv4Network(cidr)
	if !ok {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.cidr is %q, which is not a network address with a prefix such as 192.168.124.0/24",
			cidr,
		), issues)

		return
	}

	checkTemplateNetworkCIDR(template, facts, cidr, manifestNetwork, issues)
	checkTemplateNetworkGateway(template, facts, cidr, manifestNetwork, issues)
	checkTemplateNetworkDNS(template, facts, cidr, manifestNetwork, issues)
	checkTemplateNetworkScalars(template, facts, issues)
}

func checkTemplateNetworkCIDR(
	template sourcedObject,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
	issues *ManifestError,
) {
	if cidr == facts.cl.Network.CIDR {
		return
	}

	if configured, ok := parseIPv4Network(facts.cl.Network.CIDR); ok && network.Overlaps(configured) {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.cidr %s overlaps clusters.%s.network.cidr %s",
			cidr,
			facts.configKey,
			facts.cl.Network.CIDR,
		), issues)
	}

	appendIssue(&template, fmt.Sprintf(
		"spec.template.spec.network.cidr is %q but clusters.%s.network.cidr is %q",
		cidr,
		facts.configKey,
		facts.cl.Network.CIDR,
	), issues)
}

func checkTemplateNetworkGateway(
	template sourcedObject,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
	issues *ManifestError,
) {
	raw, ok := lookup(template.object, specKey, "template", specKey, "network", "gateway").(string)
	if !ok {
		return
	}

	gateway, ok := parseIPv4Address(raw)
	if !ok {
		return
	}

	if !network.Contains(gateway) {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.gateway %s is outside spec.template.spec.network.cidr %s",
			gateway,
			cidr,
		), issues)
	}

	if gateway.String() != facts.cl.Network.Gateway {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.gateway is %s but clusters.%s.network.gateway is %s",
			gateway,
			facts.configKey,
			facts.cl.Network.Gateway,
		), issues)
	}
}

func checkTemplateNetworkDNS(
	template sourcedObject,
	facts templateFacts,
	cidr string,
	network netip.Prefix,
	issues *ManifestError,
) {
	raw, ok := lookup(template.object, specKey, "template", specKey, "network", "dnsIP").(string)
	if !ok {
		return
	}

	dns, ok := parseIPv4Address(raw)
	if !ok {
		return
	}

	if !network.Contains(dns) {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.dnsIP %s is outside spec.template.spec.network.cidr %s",
			dns,
			cidr,
		), issues)
	}

	gatewayRaw, _ := lookup(template.object, specKey, "template", specKey, "network", "gateway").(string)

	gateway, hasGateway := parseIPv4Address(gatewayRaw)
	if !hasGateway || dns != gateway {
		rendered := "<missing>"
		if hasGateway {
			rendered = gateway.String()
		}

		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.dnsIP is %s but spec.template.spec.network.gateway is %s",
			dns,
			rendered,
		), issues)
	}

	if dns.String() != facts.cl.Network.DNS {
		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.dnsIP is %s but clusters.%s.network.dns is %s",
			dns,
			facts.configKey,
			facts.cl.Network.DNS,
		), issues)
	}
}

func checkTemplateNetworkScalars(
	template sourcedObject,
	facts templateFacts,
	issues *ManifestError,
) {
	for _, field := range []struct{ key, want string }{
		{"bridgeName", facts.cl.Network.BridgeName},
		{"natTable", facts.cl.Network.NATTable},
	} {
		actual, ok := lookup(template.object, specKey, "template", specKey, "network", field.key).(string)
		if !ok || actual == field.want {
			continue
		}

		appendIssue(&template, fmt.Sprintf(
			"spec.template.spec.network.%s is %q but clusters.%s.network configures %q",
			field.key,
			actual,
			facts.configKey,
			field.want,
		), issues)
	}
}

func parseIPv4Network(value string) (netip.Prefix, bool) {
	addressText, prefixText, found := strings.Cut(strings.TrimSpace(value), "/")
	if !found {
		return netip.Prefix{}, false
	}

	address, err := netip.ParseAddr(strings.TrimSpace(addressText))
	if err != nil || !address.Is4() {
		return netip.Prefix{}, false
	}

	bits, ok := parseIPv4PrefixLength(strings.TrimSpace(prefixText))
	if !ok {
		return netip.Prefix{}, false
	}

	prefix := netip.PrefixFrom(address, bits)
	if address != prefix.Masked().Addr() {
		return netip.Prefix{}, false
	}

	return prefix, true
}

func parseIPv4PrefixLength(value string) (int, bool) {
	bits := 0

	if value == "" || len(value) > 2 {
		return 0, false
	}

	for _, character := range value {
		if character < '0' || character > '9' {
			return 0, false
		}

		bits = bits*10 + int(character-'0')
	}

	return bits, bits <= 32
}

func parseIPv4Address(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(value)
	if err != nil || !address.Is4() {
		return netip.Addr{}, false
	}

	return address, true
}

// CheckSchemas validates required fields of the supported CAPI object kinds.
func CheckSchemas(paths []string) error {
	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}

	for _, item := range objects {
		if err := checkSchemaObject(item); err != nil {
			return err
		}
	}

	return nil
}

type schemaChecker struct {
	path   string
	object map[string]any
	kind   string
	name   string
}

func checkSchemaObject(item sourcedObject) error {
	o := item.object
	kind, _ := o[fieldKind].(string)
	n, _ := lookup(o, "metadata", nameKey).(string)

	c := schemaChecker{path: item.path, object: o, kind: kind, name: n}
	switch kind {
	case kindClusterClass:
		return c.checkClusterClass()
	case kindCluster:
		return c.checkCluster()
	case "ClusterResourceSet":
		return c.checkClusterResourceSet()
	case kindHypervisorClusterTemplate:
		return c.checkHypervisorClusterTemplate()
	case kindHypervisorControlPlaneTemplate:
		return c.checkHypervisorControlPlaneTemplate()
	case "HypervisorMachineTemplate":
		return c.checkHypervisorMachineTemplate()
	case "HypervisorConfigTemplate":
		return c.checkHypervisorConfigTemplate()
	default:
		return nil
	}
}

func (c schemaChecker) fail(field string) error {
	return fmt.Errorf("%s %s: invalid or missing %s", c.kind, c.name, field)
}

func (c schemaChecker) checkClusterClass() error {
	if err := c.checkClassMachineInfrastructure(); err != nil {
		return err
	}

	if err := c.checkClassTemplateVersions(); err != nil {
		return err
	}

	if err := c.checkClassTemplateIdentity(); err != nil {
		return err
	}

	return c.checkClassWorkers()
}

func (c schemaChecker) checkClassMachineInfrastructure() error {
	if lookup(c.object, specKey, fieldControlPlane, "machineInfrastructure") == nil {
		return nil
	}

	for _, field := range []string{fieldKind, nameKey} {
		if !nonempty(lookup(c.object, specKey, fieldControlPlane, "machineInfrastructure", fieldTemplateRef, field)) {
			return c.fail("spec.controlPlane.machineInfrastructure.templateRef." + field)
		}
	}

	return nil
}

func (c schemaChecker) checkClassTemplateVersions() error {
	for _, p := range [][]string{
		{specKey, infrastructureRole, fieldTemplateRef},
		{specKey, fieldControlPlane, fieldTemplateRef},
		{specKey, fieldControlPlane, "machineInfrastructure", fieldTemplateRef},
	} {
		if err := c.checkTemplateRefVersion(lookup(c.object, p...)); err != nil {
			return err
		}
	}

	return nil
}

func (c schemaChecker) checkTemplateRefVersion(ref any) error {
	m, _ := ref.(map[string]any)
	if v, ok := m["apiVersion"].(string); ok && strings.TrimSpace(v) == "" {
		return c.fail("templateRef.apiVersion")
	}

	return nil
}

func (c schemaChecker) checkClassTemplateIdentity() error {
	for _, p := range [][]string{
		{specKey, infrastructureRole, fieldTemplateRef, fieldKind},
		{specKey, infrastructureRole, fieldTemplateRef, nameKey},
		{specKey, fieldControlPlane, fieldTemplateRef, fieldKind},
		{specKey, fieldControlPlane, fieldTemplateRef, nameKey},
	} {
		if !nonempty(lookup(c.object, p...)) {
			return c.fail(strings.Join(p, "."))
		}
	}

	return nil
}

func (c schemaChecker) checkClassWorkers() error {
	workers, ok := lookup(c.object, specKey, "workers", "machineDeployments").([]any)
	if !ok || len(workers) == 0 {
		return c.fail("spec.workers.machineDeployments")
	}

	for _, w := range workers {
		if err := c.checkClassWorker(w); err != nil {
			return err
		}
	}

	return nil
}

func (c schemaChecker) checkClassWorker(w any) error {
	m, ok := w.(map[string]any)
	if !ok || !nonempty(m["class"]) || !nonempty(lookup(m, "bootstrap", fieldTemplateRef, fieldKind)) ||
		!nonempty(lookup(m, "bootstrap", fieldTemplateRef, nameKey)) ||
		!nonempty(lookup(m, infrastructureRole, fieldTemplateRef, fieldKind)) ||
		!nonempty(lookup(m, infrastructureRole, fieldTemplateRef, nameKey)) {
		return c.fail("worker class references")
	}

	for _, field := range []string{"bootstrap", infrastructureRole} {
		if err := c.checkTemplateRefVersion(lookup(m, field, fieldTemplateRef)); err != nil {
			return err
		}
	}

	return nil
}

func (c schemaChecker) checkCluster() error {
	if _, ok := c.object[specKey].(map[string]any); !ok {
		if _, exists := c.object[specKey]; !exists {
			return ManifestError{fmt.Sprintf("%s: Cluster %s: spec is missing", c.path, c.name)}
		}

		return ManifestError{fmt.Sprintf("%s: Cluster %s: spec must be a mapping", c.path, c.name)}
	}

	if !nonempty(lookup(c.object, specKey, "topology", "classRef", nameKey)) ||
		!nonempty(lookup(c.object, specKey, "topology", "version")) {
		return c.fail("cluster topology or selector label")
	}

	if _, ok := integer(lookup(c.object, specKey, "topology", fieldControlPlane, "replicas")); !ok {
		return ManifestError{
			fmt.Sprintf(
				"%s: Cluster %s: spec.topology.controlPlane.replicas must be an integer",
				c.path,
				c.name,
			),
		}
	}

	workers, ok := lookup(c.object, specKey, "topology", "workers", "machineDeployments").([]any)
	if !ok {
		return c.fail("worker deployments")
	}

	if err := c.checkClusterWorkers(workers); err != nil {
		return err
	}

	return c.checkClusterNameLabel()
}

func (c schemaChecker) checkClusterNameLabel() error {
	labels, _ := lookup(c.object, "metadata", "labels").(map[string]any)
	if _, ok := labels["cluster.x-k8s.io/cluster-name"].(string); !ok {
		return c.fail("metadata.labels cluster.x-k8s.io/cluster-name")
	}

	return nil
}

func (c schemaChecker) checkClusterWorkers(workers []any) error {
	for _, w := range workers {
		m, ok := w.(map[string]any)
		if !ok || !nonempty(m[nameKey]) || !nonempty(m["class"]) {
			return c.fail("worker identity")
		}

		if _, ok := integer(m["replicas"]); !ok {
			return c.fail("worker replicas")
		}
	}

	return nil
}

func (c schemaChecker) checkClusterResourceSet() error {
	labels, ok := lookup(c.object, specKey, "clusterSelector", "matchLabels").(map[string]any)
	if !ok || len(labels) == 0 {
		return c.fail("clusterSelector.matchLabels")
	}

	resources, ok := lookup(c.object, specKey, "resources").([]any)
	if !ok || len(resources) == 0 {
		return c.fail("resources")
	}

	for _, r := range resources {
		m, ok := r.(map[string]any)
		if !ok || !nonempty(m[fieldKind]) || !nonempty(m[nameKey]) {
			return c.fail("resource identity")
		}
	}

	return nil
}

func (c schemaChecker) checkHypervisorClusterTemplate() error {
	images, ok := lookup(c.object, specKey, "template", specKey, "images").([]any)
	if !ok || len(images) == 0 {
		return c.fail("images")
	}

	for _, v := range images {
		m, ok := v.(map[string]any)
		if !ok || !nonempty(m["version"]) || !nonempty(m["path"]) {
			return c.fail("image version or path")
		}
	}

	for _, k := range []string{"cidr", "gateway", "dnsIP", "bridgeName", "natTable"} {
		if !nonempty(lookup(c.object, specKey, "template", specKey, "network", k)) {
			return c.fail("network." + k)
		}
	}

	return nil
}

func (c schemaChecker) checkHypervisorControlPlaneTemplate() error {
	for _, k := range []string{fieldKind, nameKey} {
		if !nonempty(lookup(c.object, specKey, "template", specKey, "machineTemplate", specKey, "infrastructureRef", k)) {
			return c.fail("infrastructureRef." + k)
		}
	}

	return nil
}

func (c schemaChecker) checkHypervisorMachineTemplate() error {
	for _, k := range []string{"cpu", "ram", "disk"} {
		n, ok := integer(lookup(c.object, specKey, "template", specKey, k))
		if !ok || n == 0 {
			return ManifestError{
				fmt.Sprintf(
					"%s: HypervisorMachineTemplate %s: spec.template.spec.%s must be a positive integer",
					c.path,
					c.name,
					k,
				),
			}
		}
	}

	return nil
}

func (c schemaChecker) checkHypervisorConfigTemplate() error {
	for _, k := range []string{"clusterName", "role"} {
		if !nonempty(lookup(c.object, specKey, "template", specKey, k)) {
			return c.fail(k)
		}
	}

	return nil
}

// CheckAddons validates ClusterResourceSet selectors and, when addonDir is
// supplied, requires referenced Secrets to exist in the manifest set or there.
func CheckAddons(paths []string, addonDir string) error {
	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}

	clusters := sourcedKind(objects, kindCluster)

	sets := sourcedKind(objects, "ClusterResourceSet")
	if len(sets) == 0 {
		return nil
	}

	if len(clusters) == 0 {
		var issues ManifestError
		if addonDir != "" {
			issues = append(issues, renderIssue(
				sets[0],
				"a ClusterResourceSet is declared but no Cluster is in this manifest set to satisfy its clusterSelector; pass the manifest that declares the Cluster",
			))
		}

		if len(issues) != 0 {
			return issues
		}

		return nil
	}

	secrets := declaredSecretNames(objects)
	if addonDir != "" {
		discoverAddonSecrets(addonDir, secrets)
	}

	var issues ManifestError
	for _, set := range sets {
		issues = append(issues, checkAddonSelector(set, objects)...)
		issues = append(issues, checkResourceSetSecrets(addonDir, secrets, set)...)
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func sourcedKind(objects []sourcedObject, wanted string) []sourcedObject {
	var items []sourcedObject

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind == wanted {
			items = append(items, item)
		}
	}

	return items
}

func declaredSecretNames(objects []sourcedObject) map[string]bool {
	secrets := map[string]bool{}

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind != kindSecret {
			continue
		}

		name, ok := lookup(item.object, "metadata", nameKey).(string)
		if ok {
			secrets[name] = true
		}
	}

	return secrets
}

func checkAddonSelector(set sourcedObject, objects []sourcedObject) ManifestError {
	selector, _ := lookup(set.object, specKey, "clusterSelector", "matchLabels").(map[string]any)
	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind != kindCluster {
			continue
		}

		if selectorMatchesCluster(selector, item.object) {
			return nil
		}
	}

	available := make([]string, 0)

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		if kind != kindCluster {
			continue
		}

		name, _ := lookup(item.object, "metadata", nameKey).(string)

		label, hasLabel := lookup(
			item.object,
			"metadata",
			"labels",
			"cluster.x-k8s.io/cluster-name",
		).(string)
		if !hasLabel {
			label = "no cluster-name label"
		}

		available = append(available, fmt.Sprintf("%s(%s)", name, label))
	}

	return ManifestError{renderIssue(set, fmt.Sprintf(
		"spec.clusterSelector selects [%s] but no Cluster in this manifest set carries those labels (clusters: %s)",
		formatSelectorLabels(selector),
		strings.Join(available, ", "),
	))}
}

func selectorMatchesCluster(selector, cluster map[string]any) bool {
	labels, _ := lookup(cluster, "metadata", "labels").(map[string]any)

	for key, value := range selector {
		expected, isString := value.(string)

		actual, _ := labels[key].(string)
		if !isString || expected != actual {
			return false
		}
	}

	return true
}

func formatSelectorLabels(labels map[string]any) string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value, _ := labels[key].(string)
		parts = append(parts, fmt.Sprintf("%s=%v", key, value))
	}

	return strings.Join(parts, ", ")
}

func checkResourceSetSecrets(
	addonDir string,
	secrets map[string]bool,
	set sourcedObject,
) ManifestError {
	var issues ManifestError

	resources, _ := lookup(set.object, specKey, "resources").([]any)
	for _, v := range resources {
		resource, _ := v.(map[string]any)

		kind, _ := resource[fieldKind].(string)
		if kind != kindSecret || addonDir == "" {
			continue
		}

		name, ok := resource[nameKey].(string)
		if !ok || secrets[name] {
			continue
		}

		issues = append(issues, renderIssue(set, fmt.Sprintf(
			"spec.resources references Secret %s, which is neither declared in this manifest set nor defined by any Secret in %s; the Secret must exist before the ClusterResourceSet is applied",
			name,
			addonDir,
		)))
	}

	return issues
}

func discoverAddonSecrets(addonDir string, secrets map[string]bool) {
	if addonDir == "" {
		return
	}

	_ = filepath.WalkDir(addonDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}

		ext := filepath.Ext(entry.Name())
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}

		other, err := loadObjects([]string{path})
		if err != nil {
			return nil
		}

		for _, o := range other {
			kind, _ := o[fieldKind].(string)
			if kind == kindSecret {
				n, _ := lookup(o, "metadata", nameKey).(string)
				secrets[n] = true
			}
		}

		return nil
	})
}

// CheckImageFiles verifies explicitly referenced image files without writes.
type ManifestError []string

func (issues ManifestError) Error() string { return strings.Join(issues, "; ") }

func CheckImageFiles(paths []string, imageRoot string) error {
	var issues ManifestError

	for _, path := range uniqueManifestPaths(paths) {
		objs, err := loadObjects([]string{path})
		if err != nil {
			return err
		}

		for _, o := range objs {
			kind, _ := o[fieldKind].(string)
			if kind != kindHypervisorClusterTemplate {
				continue
			}

			images, _ := lookup(o, specKey, "template", specKey, "images").([]any)
			for index, v := range images {
				m, _ := v.(map[string]any)
				name, _ := m["path"].(string)

				exists, existsErr := imageFileExists(imageRoot, name)
				if existsErr != nil {
					return existsErr
				}

				if !exists {
					object, _ := lookup(o, "metadata", nameKey).(string)
					issues = append(
						issues,
						fmt.Sprintf(
							"%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].path %q does not exist on this host; run `k8labs image build` or point global.base_image at an existing image",
							path,
							object,
							index,
							name,
						),
					)
				}
			}
		}
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func imageFileExists(imageRoot, name string) (bool, error) {
	if name == "" {
		return false, fmt.Errorf("image path missing")
	}

	var candidates []string
	if filepath.IsAbs(name) {
		candidates = append(candidates, name)
	}

	if imageRoot != "" {
		candidates = append(candidates, filepath.Join(imageRoot, filepath.Base(name)))
	}

	exists := false

	for _, p := range candidates {
		if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() {
			exists = true
			break
		}
	}

	return exists, nil
}
