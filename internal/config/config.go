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
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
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
		Snapshots: Snapshots{Retention: Retention{3, 7}, AutoPrune: true, OnDown: "snapshot"},
	}
}

func Parse(data []byte) (Config, error) {
	c := defaults()
	var fields map[string]any
	if err := yaml.Unmarshal(data, &fields); err != nil {
		return c, err
	}
	if _, ok := fields["schema_version"]; !ok {
		return c, fmt.Errorf("schema_version is required")
	}
	_, c.defaultClusterPresent = fields["default_cluster"]
	if fields["default_cluster"] == nil {
		c.defaultClusterPresent = false
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	var more any
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		if err == nil {
			return c, fmt.Errorf("multiple configuration documents")
		}
		return c, err
	}
	if clusters, ok := fields["clusters"].(map[string]any); ok {
		required := func(m map[string]any, keys ...string) error {
			for _, key := range keys {
				if value, exists := m[key]; !exists || value == nil {
					return fmt.Errorf("missing required field %s", key)
				}
			}
			return nil
		}
		machine := func(value any) error {
			m, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("invalid machine")
			}
			return required(m, "cpu", "ram", "disk")
		}
		for _, value := range clusters {
			cl, ok := value.(map[string]any)
			if !ok {
				return c, fmt.Errorf("invalid cluster")
			}
			if err := required(cl, "kubernetes_version", "control_plane"); err != nil {
				return c, err
			}
			if err := machine(cl["control_plane"]); err != nil {
				return c, err
			}
			if workers, ok := cl["workers"].([]any); ok {
				for _, value := range workers {
					w, ok := value.(map[string]any)
					if !ok {
						return c, fmt.Errorf("invalid worker")
					}
					if err := required(w, "name", "class", "replicas", "machine"); err != nil {
						return c, err
					}
					if err := machine(w["machine"]); err != nil {
						return c, err
					}
				}
			}
		}
	}
	for i := range c.Clusters {
		network := c.Clusters[i].Network
		for _, value := range []string{network.Gateway, network.DNS} {
			ip, err := netip.ParseAddr(value)
			if err != nil || !ip.Is4() {
				return c, fmt.Errorf("invalid IPv4 address")
			}
		}
	}
	if c.Snapshots.OnDown != "snapshot" && c.Snapshots.OnDown != "skip" {
		return c, fmt.Errorf("invalid snapshots.on_down")
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	return c, nil
}

// ValidationError are semantic configuration errors in legacy order.
type ValidationError []string

func (p ValidationError) Error() string { return strings.Join(p, "; ") }

func (c Config) Validate() error {
	var p ValidationError
	addName := func(name, loc string) {
		if name == "" {
			p = append(p, loc+" must not be empty")
			return
		}
		if len(name) > 63 {
			p = append(p, fmt.Sprintf("%s %q exceeds 63 characters", loc, name))
		}
		for _, r := range name {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				p = append(
					p,
					fmt.Sprintf("%s %q must be lower-case alphanumeric or '-', and must not start or end with '-'", loc, name),
				)
				return
			}
		}
		if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
			p = append(
				p,
				fmt.Sprintf("%s %q must be lower-case alphanumeric or '-', and must not start or end with '-'", loc, name),
			)
		}
	}
	if c.SchemaVersion != 1 {
		p = append(p, fmt.Sprintf("schema_version %d is not supported; this build requires 1", c.SchemaVersion))
	}
	if c.Global.Tools.Kind == "" {
		p = append(p, "global.tools.kind must not be empty")
	}
	if c.Global.Timeouts.Default == 0 {
		p = append(p, "global.timeouts.default must be greater than zero")
	}
	for _, v := range []struct {
		name string
		n    uint64
	}{{"downloads", c.Global.Concurrency.Downloads}, {"image_pulls", c.Global.Concurrency.ImagePulls}, {"cluster_operations", c.Global.Concurrency.ClusterOperations}} {
		if v.n == 0 {
			p = append(p, "global.concurrency."+v.name+" must be greater than zero")
		}
	}
	addName(c.Management.Name, "management.name")
	if c.Snapshots.Retention.Keep == 0 {
		p = append(p, "snapshots.retention.keep must be greater than zero")
	}
	names := make([]string, 0, len(c.Clusters))
	for name := range c.Clusters {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cl := c.Clusters[name]
		pre := "clusters." + name
		addName(name, pre)
		if strings.TrimSpace(cl.KubernetesVersion) == "" {
			p = append(p, pre+".kubernetes_version must not be empty")
		}
		if cl.ControlPlane.CPU == 0 {
			p = append(p, pre+".control_plane.cpu must be greater than zero")
		}
		if cl.ControlPlane.RAM == 0 || cl.ControlPlane.Disk == 0 {
			p = append(p, pre+".control_plane.ram and "+pre+".control_plane.disk must be greater than zero")
		}
		seen := map[string]bool{}
		for _, w := range cl.Workers {
			if seen[w.Name] {
				p = append(p, fmt.Sprintf("%s.workers contains a duplicate name %q", pre, w.Name))
			}
			seen[w.Name] = true
			if w.Replicas == 0 {
				p = append(p, fmt.Sprintf("%s.workers[%s].replicas must be greater than zero", pre, w.Name))
			}
			if w.Machine.CPU == 0 || w.Machine.RAM == 0 || w.Machine.Disk == 0 {
				p = append(p, fmt.Sprintf("%s.workers[%s].machine cpu, ram, and disk must be greater than zero", pre, w.Name))
			}
		}
		prefix, err := netip.ParsePrefix(cl.Network.CIDR)
		if err != nil || !prefix.Addr().Is4() {
			p = append(p, fmt.Sprintf("%s.network.cidr %q is not an IPv4 CIDR such as 192.168.124.0/24", pre, cl.Network.CIDR))
		} else {
			if !prefix.Addr().IsPrivate() {
				p = append(p, fmt.Sprintf("%s.network.cidr %s must use a private IPv4 range", pre, cl.Network.CIDR))
			}
			if prefix.Bits() > 30 {
				p = append(p, fmt.Sprintf("%s.network.cidr %s leaves no address for a VM", pre, cl.Network.CIDR))
			}
			for _, v := range []struct{ name, addr string }{{"gateway", cl.Network.Gateway}, {"dns", cl.Network.DNS}} {
				ip, e := netip.ParseAddr(v.addr)
				if e != nil || !prefix.Contains(ip) {
					p = append(p, fmt.Sprintf("%s.network.%s %s is outside %s", pre, v.name, v.addr, cl.Network.CIDR))
				}
			}
		}
		if strings.TrimSpace(cl.Network.BridgeName) == "" {
			p = append(p, pre+".network.bridge_name must not be empty")
		} else if len(cl.Network.BridgeName) > 15 {
			p = append(p, fmt.Sprintf("%s.network.bridge_name %q exceeds the 15-byte interface limit", pre, cl.Network.BridgeName))
		}
		if strings.TrimSpace(cl.Network.NATTable) == "" {
			p = append(p, pre+".network.nat_table must not be empty")
		}
		if cl.Retention.Keep == 0 {
			p = append(p, pre+".retention.keep must be greater than zero")
		}
	}
	if !c.defaultClusterPresent && c.DefaultCluster == "" {
		if len(names) == 0 {
			p = append(p, "default_cluster is required and no clusters are defined under clusters")
		} else {
			p = append(p, "default_cluster is required; set it to one of: "+strings.Join(names, ", "))
		}
	} else if _, ok := c.Clusters[c.DefaultCluster]; !ok {
		p = append(p, fmt.Sprintf("default_cluster %q is not defined under clusters (defined: %s)", c.DefaultCluster, strings.Join(names, ", ")))
	}
	if len(p) > 0 {
		return p
	}
	return nil
}

// Discover searches upward unless explicit names a file. It does not create paths.
func Discover(explicit, start string) (Config, string, error) {
	path := explicit
	if path == "" {
		dir, err := filepath.Abs(start)
		if err != nil {
			return Config{}, "", err
		}
		for {
			candidate := filepath.Join(dir, "k8labs.yaml")
			if _, err := os.Stat(candidate); err == nil {
				path = candidate
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return Config{}, "", fmt.Errorf("no k8labs.yaml found from %s", start)
			}
			dir = parent
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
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

func ExpandPath(path, root, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(root, path)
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
	// Decode through a strict decoder because Node.Decode does not inherit KnownFields.
	b, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&v); err != nil {
		return err
	}
	*c = Cluster(v)
	return nil
}
