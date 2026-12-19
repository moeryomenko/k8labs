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
	className, _ := lookup(cluster, specKey, "topology", "classRef", nameKey).(string)
	class := classes[className]
	if class == nil {
		return fmt.Errorf(
			"%s: Cluster %s: spec.topology.classRef names ClusterClass %q but no ClusterClass is declared in this manifest set; pass the manifest that declares it",
			item.path,
			name,
			className,
		)
	}
	if err := validateClusterClassNamespace(cluster, class, name, className); err != nil {
		return err
	}
	label, _ := lookup(cluster, "metadata", "labels", "cluster.x-k8s.io/cluster-name").(string)
	if label != name {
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
	checkClusterWorkers(item, cluster, class, className, name, issues)
	return nil
}

func validateClusterClassNamespace(cluster, class map[string]any, name, className string) error {
	clusterNS, hasClusterNS := lookup(cluster, "metadata", "namespace").(string)
	classNS, hasClassNS := lookup(class, "metadata", "namespace").(string)
	if hasClusterNS != hasClassNS || clusterNS != classNS {
		return fmt.Errorf("cluster %s and ClusterClass %s namespaces differ", name, className)
	}
	return nil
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
	var locked struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err := yaml.Unmarshal(lock, &locked); err != nil {
		return err
	}
	if locked.Kubernetes.Version == "" {
		return fmt.Errorf("lock kubernetes.version missing")
	}
	classes, clusters, classesErr := loadTopologyObjects(paths)
	if classesErr != nil {
		return classesErr
	}
	configKey := name
	if cl.CAPIName != "" {
		name = cl.CAPIName
	}
	cluster, clusterErr := findTopologyCluster(name, cl, classes, clusters)
	if clusterErr != nil {
		return clusterErr
	}
	version, _ := lookup(cluster, specKey, "topology", "version").(string)
	if version == "" || version != cl.KubernetesVersion || version != locked.Kubernetes.Version {
		return fmt.Errorf(
			"cluster Kubernetes version mismatch: spec.topology.version is %q but clusters.%s.kubernetes_version is %q and versions.lock.yaml pins kubernetes.version %q",
			version,
			configKey,
			cl.KubernetesVersion,
			locked.Kubernetes.Version,
		)
	}
	return validateControlPlaneReplicas(&cl, cluster, configKey)
}

func validateControlPlaneReplicas(cl *config.Cluster, cluster map[string]any, configKey string) error {
	replicas, ok := integer(lookup(cluster, specKey, "topology", fieldControlPlane, "replicas"))
	if !ok || replicas != 1 {
		return fmt.Errorf("control plane replicas mismatch")
	}
	deployments, ok := lookup(cluster, specKey, "topology", "workers", "machineDeployments").([]any)
	if !ok {
		return fmt.Errorf("worker deployments missing")
	}
	expected := map[string]config.Worker{}
	for _, w := range cl.Workers {
		expected[w.Name] = w
	}
	return validateWorkerDeployments(deployments, expected, configKey)
}

func findTopologyCluster(
	name string,
	cl config.Cluster,
	classes map[string]bool,
	clusters []map[string]any,
) (map[string]any, error) {
	var cluster map[string]any
	for _, o := range clusters {
		n, _ := lookup(o, "metadata", nameKey).(string)
		if n == name {
			if cluster != nil {
				return nil, fmt.Errorf("duplicate Cluster %s", name)
			}
			cluster = o
		}
	}
	if cluster == nil {
		return nil, fmt.Errorf("cluster %s not found", name)
	}
	ns, _ := lookup(cluster, "metadata", "namespace").(string)
	if ns != "" && ns != cl.Namespace {
		return nil, fmt.Errorf("cluster namespace mismatch")
	}
	class, _ := lookup(cluster, specKey, "topology", "classRef", nameKey).(string)
	if class == "" || !classes[cl.Namespace+"/"+class] {
		return nil, fmt.Errorf("cluster class reference unresolved")
	}
	return cluster, nil
}

func loadTopologyObjects(paths []string) (classSet map[string]bool, clusterObjects []map[string]any, resultErr error) {
	objs, err := loadObjects(paths)
	if err != nil {
		return nil, nil, err
	}
	classes := map[string]bool{}
	var clusters []map[string]any
	for _, o := range objs {
		kind, _ := o[fieldKind].(string)
		n, _ := lookup(o, "metadata", nameKey).(string)
		switch kind {
		case kindClusterClass:
			ns, _ := lookup(o, "metadata", "namespace").(string)
			classes[ns+"/"+n] = true
			for _, path := range [][]string{{specKey, infrastructureRole, fieldTemplateRef}, {specKey, fieldControlPlane, fieldTemplateRef}, {specKey, "workers", "machineDeployments"}} {
				if lookup(o, path...) == nil {
					return nil, nil, fmt.Errorf("ClusterClass %s missing %s", n, strings.Join(path, "."))
				}
			}
		case kindCluster:
			clusters = append(clusters, o)
		case kindHypervisorClusterTemplate,
			kindHypervisorControlPlaneTemplate,
			"HypervisorMachineTemplate",
			"HypervisorConfigTemplate":
			if lookup(o, specKey, "template", specKey) == nil {
				return nil, nil, fmt.Errorf("%s %s missing spec.template.spec", kind, n)
			}
		}
	}
	return classes, clusters, nil
}

func validateWorkerDeployments(deployments []any, expected map[string]config.Worker, configKey string) error {
	seen := map[string]bool{}
	for _, item := range deployments {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid worker deployment")
		}
		n, _ := m[nameKey].(string)
		if err := checkWorkerDeployment(m, n, expected, seen, configKey); err != nil {
			return err
		}
		seen[n] = true
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("configured worker missing")
	}
	return nil
}

func checkWorkerDeployment(
	m map[string]any,
	name string,
	expected map[string]config.Worker,
	seen map[string]bool,
	configKey string,
) error {
	class, _ := m["class"].(string)
	replicas, ok := integer(m["replicas"])
	worker, exists := expected[name]
	if !exists {
		return fmt.Errorf("worker deployment mismatch %s: not configured", name)
	}
	if seen[name] {
		return fmt.Errorf("worker deployment mismatch %s: declared twice", name)
	}
	if class != worker.Class {
		return fmt.Errorf(
			"worker deployment mismatch %s: class %q does not match configured class %q",
			name,
			class,
			worker.Class,
		)
	}
	if !ok {
		return fmt.Errorf(
			"worker deployment mismatch %s: replicas must be an integer equal to %d",
			name,
			worker.Replicas,
		)
	}
	if replicas < 0 || uint64(replicas) != uint64(worker.Replicas) {
		return fmt.Errorf(
			"MachineDeployment %s declares %d replica(s) but clusters.%s.workers[%s].replicas is %d",
			name,
			replicas,
			configKey,
			name,
			worker.Replicas,
		)
	}
	return nil
}

// CheckTemplates checks the selected ClusterClass's network, image and machine
// template values against the configured cluster and lock.
func CheckTemplates(paths []string, name string, cl config.Cluster, baseImage string, lock []byte) error {
	objs, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}
	pinnedVersion, err := loadPinnedKubernetesVersion(lock)
	if err != nil {
		return err
	}
	check := newTemplateCheck(&cl, name, baseImage, pinnedVersion)
	if err := check.load(objs); err != nil {
		return err
	}
	check.resolve()
	if check.infra != nil {
		check.validateNetwork()
		if err := check.validateImages(); err != nil {
			return err
		}
	}
	if err := check.validateMachines(); err != nil {
		return err
	}
	if len(check.issues) != 0 {
		return check.issues
	}
	return nil
}

type templateCheck struct {
	cl            *config.Cluster
	configKey     string
	name          string
	baseImage     string
	pinnedVersion string
	byKind        map[string]map[string]map[string]any
	sources       map[string]string
	cluster       map[string]any
	className     string
	infraName     string
	class         map[string]any
	infra         map[string]any
	issues        ManifestError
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

func newTemplateCheck(cl *config.Cluster, name, baseImage, pinnedVersion string) *templateCheck {
	check := &templateCheck{
		cl:            cl,
		configKey:     name,
		name:          name,
		baseImage:     baseImage,
		pinnedVersion: pinnedVersion,
		byKind:        map[string]map[string]map[string]any{},
		sources:       map[string]string{},
	}
	if cl.CAPIName != "" {
		check.name = cl.CAPIName
	}
	return check
}

func (c *templateCheck) load(objs []sourcedObject) error {
	cluster := indexMachineTemplates(c.name, c.cl, objs, nil, c.byKind, c.sources)
	if cluster == nil {
		return fmt.Errorf("cluster %s not found", c.name)
	}
	c.cluster = cluster
	return nil
}

func (c *templateCheck) resolve() {
	c.className, _ = lookup(c.cluster, specKey, "topology", "classRef", nameKey).(string)
	c.class = c.byKind[kindClusterClass][c.cl.Namespace+"/"+c.className]
	if c.class == nil {
		return
	}
	c.infraName, _ = lookup(c.class, specKey, infrastructureRole, fieldTemplateRef, nameKey).(string)
	c.infra = c.byKind[kindHypervisorClusterTemplate][c.cl.Namespace+"/"+c.infraName]
}

func parseIPv4Network(value string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
	if err != nil || !prefix.Addr().Is4() || prefix.Addr() != prefix.Masked().Addr() {
		return netip.Prefix{}, false
	}
	return prefix, true
}

func parseIPv4Address(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil || !address.Is4() {
		return netip.Addr{}, false
	}
	return address, true
}

func (c *templateCheck) addIssue(format string, args ...any) {
	source := c.sources["HypervisorClusterTemplate/"+c.cl.Namespace+"/"+c.infraName]
	message := fmt.Sprintf(format, args...)
	c.issues = append(
		c.issues,
		fmt.Sprintf("%s: HypervisorClusterTemplate %s: %s", source, c.infraName, message),
	)
}

func (c *templateCheck) validateNetwork() {
	configured := c.cl.Network
	cidr, _ := lookup(c.infra, specKey, "template", specKey, "network", "cidr").(string)
	network, ok := parseIPv4Network(cidr)
	if !ok {
		c.addIssue(
			"spec.template.spec.network.cidr is %q, which is not a network address with a prefix such as 192.168.124.0/24",
			cidr,
		)
		return
	}
	c.checkNetworkCIDR(cidr, network, configured)
	c.checkNetworkGateway(cidr, network, configured)
	c.checkNetworkDNS(cidr, network, configured)
	c.checkNetworkScalars(configured)
}

func (c *templateCheck) checkNetworkCIDR(
	cidr string,
	network netip.Prefix,
	configured config.Network,
) {
	if cidr == configured.CIDR {
		return
	}
	if configuredNetwork, ok := parseIPv4Network(configured.CIDR); ok && network.Overlaps(configuredNetwork) {
		c.addIssue(
			"spec.template.spec.network.cidr %s overlaps clusters.%s.network.cidr %s (network cidr mismatch)",
			cidr,
			c.configKey,
			configured.CIDR,
		)
	}
	c.addIssue(
		"spec.template.spec.network.cidr is %q but clusters.%s.network.cidr is %q (network cidr mismatch)",
		cidr,
		c.configKey,
		configured.CIDR,
	)
}

func (c *templateCheck) checkNetworkGateway(
	cidr string,
	network netip.Prefix,
	configured config.Network,
) {
	raw, _ := lookup(c.infra, specKey, "template", specKey, "network", "gateway").(string)
	gateway, ok := parseIPv4Address(raw)
	if !ok {
		c.addIssue(
			"spec.template.spec.network.gateway is %q, which is not an IPv4 address (network gateway mismatch)",
			raw,
		)
		return
	}
	if !network.Contains(gateway) {
		c.addIssue(
			"spec.template.spec.network.gateway %s is outside spec.template.spec.network.cidr %s (network gateway mismatch)",
			gateway,
			cidr,
		)
	}
	if gateway.String() != configured.Gateway {
		c.addIssue(
			"spec.template.spec.network.gateway is %s but clusters.%s.network.gateway is %s (network gateway mismatch)",
			gateway,
			c.configKey,
			configured.Gateway,
		)
	}
}

func (c *templateCheck) checkNetworkDNS(
	cidr string,
	network netip.Prefix,
	configured config.Network,
) {
	raw, _ := lookup(c.infra, specKey, "template", specKey, "network", "dnsIP").(string)
	dns, ok := parseIPv4Address(raw)
	if !ok {
		c.addIssue(
			"spec.template.spec.network.dnsIP is %q, which is not an IPv4 address (network dnsIP mismatch)",
			raw,
		)
		return
	}
	if !network.Contains(dns) {
		c.addIssue(
			"spec.template.spec.network.dnsIP %s is outside spec.template.spec.network.cidr %s (network dnsIP mismatch)",
			dns,
			cidr,
		)
	}
	gatewayRaw, _ := lookup(c.infra, specKey, "template", specKey, "network", "gateway").(string)
	if gateway, ok := parseIPv4Address(gatewayRaw); ok && dns != gateway {
		c.addIssue(
			"spec.template.spec.network.dnsIP is %s but spec.template.spec.network.gateway is %s (network dnsIP mismatch)",
			dns,
			gateway,
		)
	}
	if dns.String() != configured.DNS {
		c.addIssue(
			"spec.template.spec.network.dnsIP is %s but clusters.%s.network.dns is %s (network dnsIP mismatch)",
			dns,
			c.configKey,
			configured.DNS,
		)
	}
}

func (c *templateCheck) checkNetworkScalars(configured config.Network) {
	for _, field := range []struct{ key, want string }{
		{"bridgeName", configured.BridgeName},
		{"natTable", configured.NATTable},
	} {
		got, _ := lookup(c.infra, specKey, "template", specKey, "network", field.key).(string)
		if got != field.want {
			c.addIssue(
				"network %s mismatch: spec.template.spec.network.%s is %q but clusters.%s.network configures %q",
				field.key,
				field.key,
				got,
				c.configKey,
				field.want,
			)
		}
	}
	if configured.DNS != configured.Gateway {
		c.addIssue("network dnsIP must match gateway")
	}
}

func (c *templateCheck) validateImages() error {
	images, ok := lookup(c.infra, specKey, "template", specKey, "images").([]any)
	if !ok || len(images) == 0 {
		return fmt.Errorf("images missing")
	}
	for index, v := range images {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid image")
		}
		image, _ := m["path"].(string)
		ver, _ := m["version"].(string)
		c.checkImage(index, image, ver)
	}
	return nil
}

func (c *templateCheck) checkImage(index int, image, ver string) {
	source := c.sources["HypervisorClusterTemplate/"+c.cl.Namespace+"/"+c.infraName]
	if filepath.Base(image) != filepath.Base(c.baseImage) {
		c.issues = append(
			c.issues,
			fmt.Sprintf(
				"%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].path is %q, whose base name %q does not match global.base_image %q",
				source,
				c.infraName,
				index,
				image,
				filepath.Base(image),
				c.baseImage,
			),
		)
	}
	if ver != c.pinnedVersion {
		c.issues = append(
			c.issues,
			fmt.Sprintf(
				"%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].version is %q but versions.lock.yaml pins kubernetes.version %s",
				source,
				c.infraName,
				index,
				ver,
				c.pinnedVersion,
			),
		)
	}
}

func (c *templateCheck) validateMachines() error {
	if c.class == nil {
		return nil
	}
	control, _ := lookup(c.class, specKey, fieldControlPlane, "machineInfrastructure", fieldTemplateRef, nameKey).(string)
	if err := c.checkMachine(control, "clusters."+c.configKey+".control_plane", c.cl.ControlPlane); err != nil {
		return err
	}
	deployments, ok := lookup(c.class, specKey, "workers", "machineDeployments").([]any)
	return validateWorkerTemplates(c.cl, c.configKey, ok, c.checkMachine, deployments)
}

func (c *templateCheck) checkMachine(template, configuredAt string, want config.Machine) error {
	o := c.byKind["HypervisorMachineTemplate"][c.cl.Namespace+"/"+template]
	if o == nil {
		return nil
	}
	for _, field := range []struct {
		key   string
		value uint64
	}{
		{"cpu", uint64(want.CPU)},
		{"ram", want.RAM},
		{"disk", want.Disk},
	} {
		got, ok := integer(lookup(o, specKey, "template", specKey, field.key))
		if !ok || got < 0 || uint64(got) != field.value {
			rendered := "missing"
			if ok {
				rendered = fmt.Sprint(got)
			}
			c.issues = append(
				c.issues,
				fmt.Sprintf(
					"%s: HypervisorMachineTemplate %s: spec.template.spec.%s is %s but %s configures %s %d",
					c.sources["HypervisorMachineTemplate/"+c.cl.Namespace+"/"+template],
					template,
					field.key,
					rendered,
					configuredAt,
					field.key,
					field.value,
				),
			)
		}
	}
	return nil
}

func indexMachineTemplates(
	name string,
	cl *config.Cluster,
	objs []sourcedObject,
	cluster map[string]any,
	byKind map[string]map[string]map[string]any,
	sources map[string]string,
) map[string]any {
	for _, item := range objs {
		o := item.object
		kind, _ := o[fieldKind].(string)
		n, _ := lookup(o, "metadata", nameKey).(string)
		if byKind[kind] == nil {
			byKind[kind] = map[string]map[string]any{}
		}
		ns, _ := lookup(o, "metadata", "namespace").(string)
		byKind[kind][ns+"/"+n] = o
		sources[kind+"/"+ns+"/"+n] = item.path
		if kind == kindCluster && n == name && (ns == "" || ns == cl.Namespace) {
			cluster = o
		}
	}
	return cluster
}

func validateWorkerTemplates(
	cl *config.Cluster,
	configKey string,
	ok bool,
	checkMachine func(template string, configuredAt string, want config.Machine) error,
	deployments []any,
) error {
	if !ok {
		return fmt.Errorf("worker classes missing")
	}
	classTemplates := map[string]string{}
	for _, item := range deployments {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid worker class")
		}
		key, _ := m["class"].(string)
		template, _ := lookup(m, infrastructureRole, fieldTemplateRef, nameKey).(string)
		if key == "" || template == "" || classTemplates[key] != "" {
			return fmt.Errorf("invalid or duplicate worker class")
		}
		classTemplates[key] = template
	}
	for _, w := range cl.Workers {
		if err := checkMachine(classTemplates[w.Class], "clusters."+configKey+".workers["+w.Name+"]", w.Machine); err != nil {
			return err
		}
	}
	return nil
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
	return c.checkClusterWorkers(workers)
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
	objs, err := loadObjects(paths)
	if err != nil {
		return err
	}
	var clusters []map[string]any
	secrets := map[string]bool{}
	for _, o := range objs {
		kind, _ := o[fieldKind].(string)
		n, _ := lookup(o, "metadata", nameKey).(string)
		if kind == kindCluster {
			clusters = append(clusters, o)
		}
		if kind == kindSecret {
			secrets[n] = true
		}
	}
	discoverAddonSecrets(addonDir, secrets)
	return validateResourceSets(addonDir, objs, clusters, secrets)
}

func validateResourceSets(addonDir string, objs, clusters []map[string]any, secrets map[string]bool) error {
	var issues ManifestError
	for _, set := range objs {
		kind, _ := set[fieldKind].(string)
		if kind != "ClusterResourceSet" {
			continue
		}
		issues = append(issues, validateResourceSet(addonDir, clusters, secrets, set)...)
	}
	if len(issues) != 0 {
		return issues
	}
	return nil
}

func validateResourceSet(
	addonDir string,
	clusters []map[string]any,
	secrets map[string]bool,
	set map[string]any,
) ManifestError {
	if len(clusters) == 0 {
		if addonDir == "" {
			return nil
		}
		return ManifestError{
			"a ClusterResourceSet is declared but no Cluster is in this manifest set to satisfy its clusterSelector; pass the manifest that declares the Cluster",
		}
	}
	var issues ManifestError
	if err := validateAddonSelector(clusters, set); err != nil {
		issues = append(issues, err.Error())
	}
	return append(issues, checkResourceSetSecrets(addonDir, secrets, set)...)
}

func checkResourceSetSecrets(addonDir string, secrets map[string]bool, set map[string]any) ManifestError {
	var issues ManifestError
	resources, _ := lookup(set, specKey, "resources").([]any)
	for _, v := range resources {
		resource, _ := v.(map[string]any)
		kind, _ := resource[fieldKind].(string)
		if kind != kindSecret || addonDir == "" {
			continue
		}
		name, _ := resource[nameKey].(string)
		if !secrets[name] {
			issues = append(
				issues,
				fmt.Sprintf(
					"spec.resources references Secret %s, which is neither declared in this manifest set nor defined by any Secret in %s",
					name,
					addonDir,
				),
			)
		}
	}
	return issues
}

func discoverAddonSecrets(addonDir string, secrets map[string]bool) {
	if addonDir != "" {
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
}

func validateAddonSelector(clusters []map[string]any, set map[string]any) error {
	selector, ok := lookup(set, specKey, "clusterSelector", "matchLabels").(map[string]any)
	if !ok || len(selector) == 0 {
		return fmt.Errorf("invalid ClusterResourceSet selector")
	}
	for _, cluster := range clusters {
		if selectorMatchesCluster(selector, cluster) {
			return nil
		}
	}
	return fmt.Errorf(
		"spec.clusterSelector selects [%s] but no Cluster in this manifest set carries those labels",
		formatSelectorLabels(selector),
	)
}

func selectorMatchesCluster(selector, cluster map[string]any) bool {
	labels, _ := lookup(cluster, "metadata", "labels").(map[string]any)
	for k, v := range selector {
		expected, isString := v.(string)
		actual, _ := labels[k].(string)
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
		parts = append(parts, fmt.Sprintf("%s=%v", key, labels[key]))
	}
	return strings.Join(parts, ", ")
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
