// Package config reads the legacy v1 configuration without host side effects.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	legacyTimeoutsKey    = "timeouts"
	legacyConcurrencyKey = "concurrency"
	legacyOnDownSnapshot = "snapshot"
	legacyGlobalKey      = "global"
	legacyBuildKey       = "build"
	legacyPrepareKey     = "prepare"
	yamlNullTag          = "!!null"
	yamlStringTag        = "!!str"
	yamlMergeTag         = "!!merge"
)

type Config struct {
	SchemaVersion         int                `yaml:"schema_version"`
	DefaultCluster        string             `yaml:"default_cluster"`
	Global                Global             `yaml:"global"`
	Management            Management         `yaml:"management"`
	Clusters              map[string]Cluster `yaml:"clusters"`
	Snapshots             Snapshots          `yaml:"snapshots"`
	defaultClusterPresent bool
}
type Global struct {
	CacheRoot      string      `yaml:"cache_root"`
	AgentConfigDir string      `yaml:"agent_config_dir"`
	SnapshotDir    string      `yaml:"snapshot_dir"`
	LockDir        string      `yaml:"lock_dir"`
	BaseImage      string      `yaml:"base_image"`
	Firmware       string      `yaml:"firmware"`
	Tools          Tools       `yaml:"tools"`
	Timeouts       Timeouts    `yaml:"timeouts"`
	Concurrency    Concurrency `yaml:"concurrency"`
	Build          Build       `yaml:"build"`
}
type Tools struct {
	Kind            string `yaml:"kind"`
	Kubectl         string `yaml:"kubectl"`
	Clusterctl      string `yaml:"clusterctl"`
	Podman          string `yaml:"podman"`
	Skopeo          string `yaml:"skopeo"`
	CloudHypervisor string `yaml:"cloud_hypervisor"`
	Systemctl       string `yaml:"systemctl"`
	Openssl         string `yaml:"openssl"`
	Etcdctl         string `yaml:"etcdctl"`
}
type Timeouts struct {
	Default       uint64 `yaml:"default"`
	KindReady     uint64 `yaml:"kind_ready"`
	CAPIReady     uint64 `yaml:"capi_ready"`
	ClusterReady  uint64 `yaml:"cluster_ready"`
	NodesReady    uint64 `yaml:"nodes_ready"`
	ClusterDelete uint64 `yaml:"cluster_delete"`
	Snapshot      uint64 `yaml:"snapshot"`
}
type Concurrency struct {
	Downloads         uint64 `yaml:"downloads"`
	ImagePulls        uint64 `yaml:"image_pulls"`
	ClusterOperations uint64 `yaml:"cluster_operations"`
}
type Build struct {
	BakeImage   string `yaml:"bake_image"`
	TemplateDir string `yaml:"template_dir"`
	Only        string `yaml:"only"`
	VarFile     string `yaml:"var_file"`
	Prepare     string `yaml:"prepare"`
}
type Management struct {
	Name              string `yaml:"name"`
	KindConfig        string `yaml:"kind_config"`
	LockFile          string `yaml:"lock_file"`
	CacheRoot         string `yaml:"cache_root"`
	CAPINamespace     string `yaml:"capi_namespace"`
	ProviderNamespace string `yaml:"provider_namespace"`
}
type Cluster struct {
	Namespace         string    `yaml:"namespace"`
	CAPIName          string    `yaml:"capi_name"`
	Manifest          string    `yaml:"manifest"`
	Kubeconfig        string    `yaml:"kubeconfig"`
	KubernetesVersion string    `yaml:"kubernetes_version"`
	Network           Network   `yaml:"network"`
	ControlPlane      Machine   `yaml:"control_plane"`
	Workers           []Worker  `yaml:"workers"`
	Retention         Retention `yaml:"retention"`
	capiNamePresent   bool
}

// CAPIObjectName returns the configured capi_name, falling back to the map key
// only when capi_name was absent. An explicitly empty capi_name stays empty.
func (c Cluster) CAPIObjectName(key string) string {
	if c.capiNamePresent || c.CAPIName != "" {
		return c.CAPIName
	}

	return key
}

type Network struct {
	BridgeName   string `yaml:"bridge_name"`
	CIDR         string `yaml:"cidr"`
	Gateway      string `yaml:"gateway"`
	DNS          string `yaml:"dns"`
	NATTable     string `yaml:"nat_table"`
	WANInterface string `yaml:"wan_interface"`
}
type Machine struct {
	CPU  uint16 `yaml:"cpu"`
	RAM  uint64 `yaml:"ram"`
	Disk uint64 `yaml:"disk"`
}
type Worker struct {
	Name     string  `yaml:"name"`
	Class    string  `yaml:"class"`
	Replicas uint32  `yaml:"replicas"`
	Machine  Machine `yaml:"machine"`
}
type Retention struct {
	Keep                 uint64 `yaml:"keep"`
	StagingRetentionDays uint64 `yaml:"staging_retention_days"`
}
type Snapshots struct {
	Retention Retention `yaml:"retention"`
	AutoPrune bool      `yaml:"auto_prune"`
	OnDown    string    `yaml:"on_down"`
}

func envPath(key, suffix string) string {
	v := os.Getenv(key)
	if !filepath.IsAbs(v) {
		return ""
	}

	return filepath.Join(v, suffix)
}

func defaults() Config {
	cacheRoot := envPath("K8LABS_CACHE_ROOT", "")
	if cacheRoot == "" {
		cacheRoot = envPath("XDG_CACHE_HOME", "k8labs")
	}

	if cacheRoot == "" {
		cacheRoot = "~/.cache/k8labs"
	}

	agent := envPath("XDG_CONFIG_HOME", "k8labs/host-agent")
	if agent == "" {
		agent = "~/.config/k8labs/host-agent"
	}

	snapshots := envPath("XDG_STATE_HOME", "k8labs/snapshots")
	if snapshots == "" {
		snapshots = "~/.local/state/k8labs/snapshots"
	}

	locks := envPath("XDG_STATE_HOME", "k8labs/locks")
	if locks == "" {
		locks = "~/.local/state/k8labs/locks"
	}

	return Config{
		Global: Global{
			CacheRoot:      cacheRoot,
			AgentConfigDir: agent,
			SnapshotDir:    snapshots,
			LockDir:        locks,
			BaseImage:      "build/k8labs-base.qcow2",
			Firmware:       "build/CLOUDHV.fd",
			Tools: Tools{
				Kind:            "kind",
				Kubectl:         "kubectl",
				Clusterctl:      "clusterctl",
				Podman:          "podman",
				Skopeo:          "skopeo",
				CloudHypervisor: "cloud-hypervisor",
				Systemctl:       "systemctl",
				Openssl:         "openssl",
				Etcdctl:         "etcdctl",
			},
			Timeouts:    Timeouts{600, 300, 300, 1800, 600, 600, 120},
			Concurrency: Concurrency{4, 2, 1},
			Build: Build{
				"localhost/k8labs-bake:dev",
				"packer",
				"cloud-hypervisor.base",
				"vars.pkrvars.hcl",
				"scripts/prepare-esp-image.sh",
			},
		},
		Management: Management{
			Name:              "k8labs-mgmt",
			KindConfig:        "kind.yaml",
			LockFile:          "versions.lock.yaml",
			CAPINamespace:     "capi-system",
			ProviderNamespace: "hypervisor-system",
		},
		Snapshots: Snapshots{Retention: Retention{3, 7}, AutoPrune: true, OnDown: legacyOnDownSnapshot},
	}
}

func Parse(data []byte) (Config, error) {
	c := defaults()

	document, normalizedData, fields, err := parseConfigDocument(data)
	if err != nil {
		return c, err
	}

	_, c.defaultClusterPresent = fields["default_cluster"]
	if fields["default_cluster"] == nil {
		c.defaultClusterPresent = false
	}

	if err := validateConfigNode(document, reflect.TypeOf(c), nil); err != nil {
		return c, err
	}

	if err := decodeStrictConfig(normalizedData, &c); err != nil {
		return c, err
	}

	if err := applyNullConfigStrings(document, reflect.ValueOf(&c).Elem(), nil); err != nil {
		return c, err
	}

	if err := validateRawConfigFields(fields); err != nil {
		return c, err
	}

	if err := validateConfigSemantics(&c); err != nil {
		return c, err
	}

	return c, nil
}

func parseConfigDocument(data []byte) (document *yaml.Node, normalized []byte, fields map[string]any, err error) {
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		return nil, nil, nil, fmt.Errorf("invalid UTF-8 byte order mark")
	}

	document, err = decodeConfigDocument(data)
	if err != nil {
		return nil, nil, nil, err
	}

	document, normalized, err = normalizeConfigDocument(document)
	if err != nil {
		return nil, nil, nil, err
	}

	if err := yaml.Unmarshal(normalized, &fields); err != nil {
		return nil, nil, nil, err
	}

	if _, ok := fields["schema_version"]; !ok {
		return nil, nil, nil, fmt.Errorf("schema_version is required")
	}

	return document, normalized, fields, nil
}

func decodeStrictConfig(data []byte, c *Config) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)

	if err := dec.Decode(c); err != nil {
		return err
	}

	var more any
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("multiple configuration documents")
		}

		return err
	}

	return nil
}

func validateRawConfigFields(fields map[string]any) error {
	if err := validateRawTopNumbers(fields); err != nil {
		return err
	}

	if err := validateRawClusterRetention(fields); err != nil {
		return err
	}

	clusters, ok := fields["clusters"].(map[string]any)
	if !ok {
		return nil
	}

	for _, value := range clusters {
		cl, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid cluster")
		}

		if err := requiredFields(cl, "kubernetes_version", "control_plane"); err != nil {
			return err
		}

		if err := validateMachineMap(cl["control_plane"]); err != nil {
			return err
		}

		if err := validateRawWorkers(cl); err != nil {
			return err
		}
	}

	return nil
}

func validateRawTopNumbers(fields map[string]any) error {
	if err := requireRawIntegersAt(fields, []string{"schema_version"}); err != nil {
		return err
	}

	if global, ok := fields[legacyGlobalKey].(map[string]any); ok {
		if err := requireRawIntegersAt(
			global,
			[]string{legacyTimeoutsKey, "default"},
			[]string{legacyTimeoutsKey, "kind_ready"},
			[]string{legacyTimeoutsKey, "capi_ready"},
			[]string{legacyTimeoutsKey, "cluster_ready"},
			[]string{legacyTimeoutsKey, "nodes_ready"},
			[]string{legacyTimeoutsKey, "cluster_delete"},
			[]string{legacyTimeoutsKey, "snapshot"},
			[]string{legacyConcurrencyKey, "downloads"},
			[]string{legacyConcurrencyKey, "image_pulls"},
			[]string{legacyConcurrencyKey, "cluster_operations"},
		); err != nil {
			return err
		}
	}

	if snapshots, ok := fields["snapshots"].(map[string]any); ok {
		return requireRawIntegersAt(
			snapshots,
			[]string{"retention", "keep"},
			[]string{"retention", "staging_retention_days"},
		)
	}

	return nil
}

func validateRawClusterRetention(fields map[string]any) error {
	clusters, ok := fields["clusters"].(map[string]any)
	if !ok {
		return nil
	}

	for _, value := range clusters {
		cl, ok := value.(map[string]any)
		if !ok {
			continue
		}

		if retention, ok := cl["retention"].(map[string]any); ok {
			if err := requireRawIntegersAt(
				retention,
				[]string{"keep"},
				[]string{"staging_retention_days"},
			); err != nil {
				return err
			}
		}
	}

	return nil
}

func requireRawIntegersAt(root map[string]any, paths ...[]string) error {
	for _, path := range paths {
		if err := validateRawIntegerAt(root, path); err != nil {
			return err
		}
	}

	return nil
}

func validateRawIntegerAt(root map[string]any, path []string) error {
	var current any = root
	for _, key := range path {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}

		value, exists := mapping[key]
		if !exists {
			return nil
		}

		current = value
	}

	if !isRawInteger(current) {
		return fmt.Errorf("field %s must be an integer", strings.Join(path, "."))
	}

	return nil
}

func isRawInteger(value any) bool {
	switch value.(type) {
	case int, int64, uint64:
		return true
	default:
		return false
	}
}

func validateRawWorkers(cl map[string]any) error {
	workers, ok := cl["workers"].([]any)
	if !ok {
		return nil
	}

	for _, value := range workers {
		w, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid worker")
		}

		if err := requiredFields(w, "name", "class", "replicas", "machine"); err != nil {
			return err
		}

		if err := requireRawIntegersAt(w, []string{"replicas"}); err != nil {
			return err
		}

		if err := validateMachineMap(w["machine"]); err != nil {
			return err
		}
	}

	return nil
}

func requiredFields(m map[string]any, keys ...string) error {
	for _, key := range keys {
		if _, exists := m[key]; !exists {
			return fmt.Errorf("missing required field %s", key)
		}
	}

	return nil
}

func validateMachineMap(value any) error {
	m, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid machine")
	}

	if err := requiredFields(m, "cpu", "ram", "disk"); err != nil {
		return err
	}

	return requireRawIntegersAt(m, []string{"cpu"}, []string{"ram"}, []string{"disk"})
}

func validateConfigSemantics(c *Config) error {
	for i := range c.Clusters {
		network := c.Clusters[i].Network
		for _, value := range []string{network.Gateway, network.DNS} {
			ip, err := netip.ParseAddr(value)
			if err != nil || !ip.Is4() {
				return fmt.Errorf("invalid IPv4 address")
			}
		}
	}

	if c.Snapshots.OnDown != legacyOnDownSnapshot && c.Snapshots.OnDown != "skip" {
		return fmt.Errorf("invalid snapshots.on_down")
	}

	return c.Validate()
}

// ValidationError are semantic configuration errors in legacy order.
type ValidationError []string

func (p ValidationError) Error() string { return strings.Join(p, "; ") }

func (c Config) Validate() error {
	var p ValidationError
	validateConfigScalars(c, &p)

	names := sortedConfigClusterNames(c.Clusters)
	for _, name := range names {
		validateClusterConfig(name, c.Clusters[name], &p)
	}

	validateDefaultClusterConfig(c, names, &p)

	if len(p) > 0 {
		return p
	}

	return nil
}

func validateConfigScalars(c Config, p *ValidationError) {
	if c.SchemaVersion != 1 {
		*p = append(*p, fmt.Sprintf("schema_version %d is not supported; this build requires 1", c.SchemaVersion))
	}

	if c.Global.Tools.Kind == "" {
		*p = append(*p, "global.tools.kind must not be empty")
	}

	if c.Global.Timeouts.Default == 0 {
		*p = append(*p, "global.timeouts.default must be greater than zero")
	}

	for _, v := range []struct {
		name string
		n    uint64
	}{{"downloads", c.Global.Concurrency.Downloads}, {"image_pulls", c.Global.Concurrency.ImagePulls}, {"cluster_operations", c.Global.Concurrency.ClusterOperations}} {
		if v.n == 0 {
			*p = append(*p, "global.concurrency."+v.name+" must be greater than zero")
		}
	}

	appendNameProblems(p, c.Management.Name, "management.name")

	if c.Snapshots.Retention.Keep == 0 {
		*p = append(*p, "snapshots.retention.keep must be greater than zero")
	}
}

func appendNameProblems(p *ValidationError, name, loc string) {
	if name == "" {
		*p = append(*p, loc+" must not be empty")
		return
	}

	if len(name) > 63 {
		*p = append(*p, fmt.Sprintf("%s %q exceeds 63 characters", loc, name))
	}

	for _, r := range name {
		if !validNameRune(r) {
			*p = append(
				*p,
				fmt.Sprintf("%s %q must be lower-case alphanumeric or '-', and must not start or end with '-'", loc, name),
			)

			return
		}
	}

	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		*p = append(
			*p,
			fmt.Sprintf("%s %q must be lower-case alphanumeric or '-', and must not start or end with '-'", loc, name),
		)
	}
}

func validNameRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-'
}

func sortedConfigClusterNames(clusters map[string]Cluster) []string {
	names := make([]string, 0, len(clusters))
	for name := range clusters {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func validateClusterConfig(name string, cl Cluster, p *ValidationError) {
	pre := "clusters." + name
	appendNameProblems(p, name, pre)
	validateClusterVersionAndMachine(cl, pre, p)
	validateClusterCIDR(cl.Network, pre, p)
	validateClusterBridgeAndNAT(cl.Network, pre, p)

	if cl.Retention.Keep == 0 {
		*p = append(*p, pre+".retention.keep must be greater than zero")
	}
}

func validateClusterVersionAndMachine(cl Cluster, pre string, p *ValidationError) {
	if strings.TrimSpace(cl.KubernetesVersion) == "" {
		*p = append(*p, pre+".kubernetes_version must not be empty")
	}

	if cl.ControlPlane.CPU == 0 {
		*p = append(*p, pre+".control_plane.cpu must be greater than zero")
	}

	if cl.ControlPlane.RAM == 0 || cl.ControlPlane.Disk == 0 {
		*p = append(*p, pre+".control_plane.ram and "+pre+".control_plane.disk must be greater than zero")
	}

	validateClusterWorkers(cl.Workers, pre, p)
}

func validateClusterWorkers(workers []Worker, pre string, p *ValidationError) {
	seen := map[string]bool{}
	for _, w := range workers {
		if seen[w.Name] {
			*p = append(*p, fmt.Sprintf("%s.workers contains a duplicate name %q", pre, w.Name))
		}

		seen[w.Name] = true
		if w.Replicas == 0 {
			*p = append(*p, fmt.Sprintf("%s.workers[%s].replicas must be greater than zero", pre, w.Name))
		}

		if w.Machine.CPU == 0 || w.Machine.RAM == 0 || w.Machine.Disk == 0 {
			*p = append(*p, fmt.Sprintf("%s.workers[%s].machine cpu, ram, and disk must be greater than zero", pre, w.Name))
		}
	}
}

func validateClusterCIDR(network Network, pre string, p *ValidationError) {
	prefix, err := netip.ParsePrefix(network.CIDR)
	if err != nil || !prefix.Addr().Is4() {
		*p = append(*p, fmt.Sprintf("%s.network.cidr %q is not an IPv4 CIDR such as 192.168.124.0/24", pre, network.CIDR))
		return
	}

	if !prefix.Addr().IsPrivate() {
		*p = append(*p, fmt.Sprintf("%s.network.cidr %s must use a private IPv4 range", pre, network.CIDR))
	}

	if prefix.Bits() > 30 {
		*p = append(*p, fmt.Sprintf("%s.network.cidr %s leaves no address for a VM", pre, network.CIDR))
	}

	for _, v := range []struct{ name, addr string }{{"gateway", network.Gateway}, {"dns", network.DNS}} {
		ip, e := netip.ParseAddr(v.addr)
		if e != nil || !prefix.Contains(ip) {
			*p = append(*p, fmt.Sprintf("%s.network.%s %s is outside %s", pre, v.name, v.addr, network.CIDR))
		}
	}
}

func validateClusterBridgeAndNAT(network Network, pre string, p *ValidationError) {
	if strings.TrimSpace(network.BridgeName) == "" {
		*p = append(*p, pre+".network.bridge_name must not be empty")
	} else if len(network.BridgeName) > 15 {
		*p = append(*p, fmt.Sprintf("%s.network.bridge_name %q exceeds the 15-byte interface limit", pre, network.BridgeName))
	}

	if strings.TrimSpace(network.NATTable) == "" {
		*p = append(*p, pre+".network.nat_table must not be empty")
	}
}

func validateDefaultClusterConfig(c Config, names []string, p *ValidationError) {
	if !c.defaultClusterPresent && c.DefaultCluster == "" {
		if len(names) == 0 {
			*p = append(*p, "default_cluster is required and no clusters are defined under clusters")
		} else {
			*p = append(*p, "default_cluster is required; set it to one of: "+strings.Join(names, ", "))
		}
	} else if _, ok := c.Clusters[c.DefaultCluster]; !ok {
		*p = append(*p, fmt.Sprintf("default_cluster %q is not defined under clusters (defined: %s)", c.DefaultCluster, strings.Join(names, ", ")))
	}
}

// Discover searches upward unless explicit names a file. It does not create paths.
func Discover(explicit, start string) (Config, string, error) {
	path, err := discoverConfigPath(explicit, start)
	if err != nil {
		return Config{}, "", err
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, path, fmt.Errorf("configuration error: failed to read %s", path)
	}

	if !utf8.Valid(b) {
		return Config{}, path, fmt.Errorf("configuration error: failed to read %s", path)
	}

	c, err := Parse(b)
	if err != nil {
		if problems, ok := errors.AsType[ValidationError](err); ok {
			return c, path, fmt.Errorf("configuration error: invalid %s\n  - %s", path, strings.Join(problems, "\n  - "))
		}

		return c, path, fmt.Errorf("configuration error: invalid %s", path)
	}

	return c, path, nil
}

func discoverConfigPath(explicit, start string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}

	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}

	return searchConfigUpwards(dir, start)
}

func searchConfigUpwards(dir, start string) (string, error) {
	for {
		candidate := JoinPath(dir, "k8labs.yaml")
		if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
			return candidate, nil
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf(
				"configuration error: invalid %s\n  - no k8labs.yaml found in %s or any parent directory; pass --config or create one",
				start,
				start,
			)
		}

		dir = parent
	}
}

// JoinPath joins a legacy relative path to a base without cleaning the result.
func JoinPath(base, path string) string {
	if path == "" {
		if base == "" || strings.HasSuffix(base, "/") {
			return base
		}

		return base + "/"
	}

	if filepath.IsAbs(path) {
		return path
	}

	if base == "" {
		return path
	}

	if strings.HasSuffix(base, "/") {
		return base + path
	}

	return base + "/" + path
}

// ParentPath returns the parent prefix of a legacy path without cleaning it.
func ParentPath(path string) string {
	if path == "" {
		return ""
	}

	index := strings.LastIndex(path, "/")
	if index < 0 {
		return ""
	}

	if index == 0 {
		return "/"
	}

	return path[:index]
}

// ExpandPath mirrors legacy path expansion and joining without lexical cleaning.
func ExpandPath(path, root, home string) string {
	if strings.HasPrefix(path, "~") {
		return JoinPath(home, strings.TrimLeft(path[1:], "/"))
	}

	return JoinPath(root, path)
}

// UnmarshalYAML ignores unknown fields inside the bake settings like the
// historical schema did.
func (b *Build) UnmarshalYAML(node *yaml.Node) error {
	type buildAlias Build

	v := buildAlias(*b)
	if err := node.Decode(&v); err != nil {
		return err
	}

	*b = Build(v)

	return nil
}

// UnmarshalYAML applies defaults separately for each map entry.
func (c *Cluster) UnmarshalYAML(node *yaml.Node) error {
	type clusterAlias Cluster

	v := clusterAlias{
		Namespace: "default",
		Manifest:  "capi/cluster.yaml",
		Network: Network{
			BridgeName: "k8sbr0",
			CIDR:       "192.168.124.0/24",
			Gateway:    "192.168.124.1",
			DNS:        "192.168.124.1",
			NATTable:   "k8slab",
		},
		Retention: Retention{Keep: 3, StagingRetentionDays: 7},
	}
	// Resolve aliases first because Node.Decode does not inherit KnownFields and
	// marshaling a detached node cannot resolve anchors declared elsewhere.
	resolved, err := resolveYAMLNode(node, map[*yaml.Node]bool{})
	if err != nil {
		return err
	}

	b, err := yaml.Marshal(resolved)
	if err != nil {
		return err
	}

	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)

	if err := dec.Decode(&v); err != nil {
		return err
	}

	*c = Cluster(v)
	c.capiNamePresent = clusterHasCAPIName(resolved)

	return nil
}

func clusterHasCAPIName(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.MappingNode {
		return false
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		key, value := node.Content[index], node.Content[index+1]
		if key.Value == "capi_name" {
			return value.Tag != yamlNullTag
		}
	}

	return false
}
