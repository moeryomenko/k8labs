package create

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const controlPlaneMarker = "control-plane"

// NodeName returns the conventional Docker-backed Kind node container name.
func NodeName(kindCluster string) string {
	return kindCluster + "-control-plane"
}

// KindNodesSpec returns `kind get nodes --name <cluster>`.
func KindNodesSpec(kind, kindCluster string) CommandSpec {
	return CommandSpec{
		Program: kind,
		Args:    []string{commandGet, "nodes", "--name", kindCluster},
	}
}

// ParseNode returns the first node in a `kind get nodes` listing.
func ParseNode(document, kindCluster string) string {
	for line := range strings.SplitSeq(document, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}

	return NodeName(kindCluster)
}

// CAPIStateSpec returns the kubectl command listing Cluster API clusters.
func CAPIStateSpec(kubectl, context string) CommandSpec {
	return CommandSpec{
		Program: kubectl,
		Args: []string{
			"--context", context,
			commandGet, "clusters.cluster.x-k8s.io",
			"--all-namespaces",
			"-o", "yaml",
		},
	}
}

// HypervisorMachinesSpec returns the kubectl command listing HypervisorMachines.
func HypervisorMachinesSpec(kubectl, context string) CommandSpec {
	return CommandSpec{
		Program: kubectl,
		Args: []string{
			"--context", context,
			commandGet, "hypervisormachines.infrastructure.cluster.x-k8s.io",
			"--all-namespaces",
			"-o", "yaml",
		},
	}
}

// ParseMachines extracts sorted unique machine names from a HypervisorMachine list.
func ParseMachines(document string) ([]string, error) {
	var root any
	if err := yaml.Unmarshal([]byte(document), &root); err != nil {
		return nil, fmt.Errorf("HypervisorMachine list is not YAML: %w", err)
	}

	object, ok := root.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("HypervisorMachine list has no items")
	}

	items, ok := object["items"].([]any)
	if !ok {
		return nil, fmt.Errorf("HypervisorMachine list has no items")
	}

	machines := make([]string, 0, len(items))

	for _, item := range items {
		name, ok := machineName(item)
		if ok {
			machines = append(machines, name)
		}
	}

	sort.Strings(machines)
	machines = slices.Compact(machines)

	return machines, nil
}

func machineName(item any) (string, bool) {
	object, ok := item.(map[string]any)
	if !ok {
		return "", false
	}

	if metadata, ok := object["metadata"].(map[string]any); ok {
		if name, ok := metadata["name"].(string); ok {
			return name, true
		}
	}

	spec, ok := object["spec"].(map[string]any)
	if !ok {
		return "", false
	}

	reference, ok := spec["machineRef"].(map[string]any)
	if !ok {
		return "", false
	}

	name, ok := reference["name"].(string)

	return name, ok
}

// IsControlPlane reports whether a machine name marks a control-plane VM.
func IsControlPlane(machine string) bool {
	return strings.Contains(machine, controlPlaneMarker)
}

// VMDisk is the root qcow2 source of one HostAgent VM.
type VMDisk struct {
	Machine string
	Source  string
	Root    bool
}

// DiscoverDisks returns existing root disks in machine order.
func DiscoverDisks(hostState string, machines []string) []VMDisk {
	disks := make([]VMDisk, 0, len(machines))

	for _, machine := range machines {
		source := filepath.Join(hostState, "vms", machine+"-root.qcow2")

		info, err := os.Stat(source)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}

		disks = append(disks, VMDisk{Machine: machine, Source: source})
	}

	return disks
}

// VMFileName returns the snapshot file name for a copied machine disk.
func VMFileName(machine string) string {
	return VMPrefix + machine + VMSuffix
}
