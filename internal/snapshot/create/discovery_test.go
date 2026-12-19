package create

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKindNodesSpecAndNodeParsing(t *testing.T) {
	spec := KindNodesSpec("kind", testKindCluster)
	if got := spec.Argv(); !equalStrings(got, []string{"kind", commandGet, "nodes", testNameFlag, testKindCluster}) {
		t.Fatalf("KindNodesSpec argv = %v", got)
	}

	if got := ParseNode("node-a\nnode-b\n", testKindCluster); got != "node-a" {
		t.Fatalf("ParseNode = %q", got)
	}

	if got := ParseNode("  \n", testKindCluster); got != testNodeName {
		t.Fatalf("ParseNode fallback = %q", got)
	}

	if got := NodeName(testKindCluster); got != testNodeName {
		t.Fatalf("NodeName = %q", got)
	}

	if got := NewSnapshotTools(testPodman, testKubectl, testKind, testContextName).KindCluster(); got != testKindCluster {
		t.Fatalf("KindCluster = %q", got)
	}
}

func TestDiscoverNodeAsksKindAndRecordsName(t *testing.T) {
	runner := NewRecordingRunner().WithStdout("get nodes --name", "ip-node\n")
	tools := NewSnapshotTools(testPodman, testKubectl, testKind, testContextName)

	node, err := tools.DiscoverNode(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if node != "ip-node" || tools.Node != "ip-node" {
		t.Fatalf("DiscoverNode = %q, tools.Node = %q", node, tools.Node)
	}

	if got := runner.Argv(); len(got) != 1 || !equalStrings(got[0], []string{
		testKind, commandGet, "nodes", testNameFlag, testKindCluster,
	}) {
		t.Fatalf("DiscoverNode commands = %v", got)
	}
}

func TestCAPIAndHypervisorMachineSpecs(t *testing.T) {
	capi := CAPIStateSpec(testKubectl, testContextName)

	want := []string{
		testKubectl, "--context", testContextName,
		"get", "clusters.cluster.x-k8s.io", "--all-namespaces", "-o", "yaml",
	}
	if got := capi.Argv(); !equalStrings(got, want) {
		t.Fatalf("CAPIStateSpec argv = %v", got)
	}

	machines := HypervisorMachinesSpec(testKubectl, testContextName)

	want = []string{
		testKubectl, "--context", testContextName,
		"get", "hypervisormachines.infrastructure.cluster.x-k8s.io",
		"--all-namespaces", "-o", "yaml",
	}
	if got := machines.Argv(); !equalStrings(got, want) {
		t.Fatalf("HypervisorMachinesSpec argv = %v", got)
	}
}

func TestParseMachinesReadsMetadataAndMachineRef(t *testing.T) {
	document := "items:\n" +
		"  - metadata:\n      name: worker-b\n" +
		"  - spec:\n      machineRef:\n        name: worker-a\n" +
		"  - metadata:\n      name: worker-b\n"

	machines, err := ParseMachines(document)
	if err != nil {
		t.Fatal(err)
	}

	if len(machines) != 2 || machines[0] != "worker-a" || machines[1] != "worker-b" {
		t.Fatalf("ParseMachines = %v", machines)
	}

	if _, err = ParseMachines("items: not-a-list"); err == nil || !strings.Contains(err.Error(), "no items") {
		t.Fatalf("ParseMachines invalid items = %v", err)
	}

	if _, err = ParseMachines(":\n  - ["); err == nil || !strings.Contains(err.Error(), "not YAML") {
		t.Fatalf("ParseMachines invalid YAML = %v", err)
	}
}

func TestDiscoverDisksKeepsMachineOrderAndSkipsMissing(t *testing.T) {
	root := t.TempDir()
	vms := filepath.Join(root, "vms")

	if err := os.MkdirAll(vms, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, machine := range []string{testMachineWorker, testMachineCP} {
		writeTestFile(t, filepath.Join(vms, machine+"-root.qcow2"), "disk "+machine)
	}

	machines := []string{testMachineCP, "missing-machine", testMachineWorker}
	disks := DiscoverDisks(root, machines)

	if len(disks) != 2 || disks[0].Machine != testMachineCP || disks[1].Machine != testMachineWorker {
		t.Fatalf("DiscoverDisks = %+v", disks)
	}

	if disks[0].Source != filepath.Join(vms, testMachineCP+"-root.qcow2") {
		t.Fatalf("disk source = %q", disks[0].Source)
	}

	if !IsControlPlane(testMachineCP) || IsControlPlane(testMachineWorker) {
		t.Fatal("IsControlPlane classification mismatch")
	}

	if got := VMFileName(testMachineWorker); got != "vm-"+testMachineWorker+".qcow2" {
		t.Fatalf("VMFileName = %q", got)
	}
}
