//go:build linux

package liveup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// captureOwners enumerates exact HypervisorMachine UIDs under the owned
// management API. The workload and all infrastructure machines are checked
// again before sending them to any mutating HostAgent call.
func (t *target) captureOwners(ctx context.Context) (map[string]bool, error) {
	if _, err := t.managementUID(ctx); err != nil {
		return nil, err
	}

	raw, err := t.kubectl(ctx, nil, "get", "hypervisormachines.infrastructure.cluster.x-k8s.io", "-A", "-o", "json")
	if err != nil {
		return nil, err
	}

	var list unstructured.UnstructuredList

	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}

	if len(list.Items) != t.nodes {
		return nil, fmt.Errorf("expected %d live infrastructure machines, observed %d", t.nodes, len(list.Items))
	}

	owners := make(map[string]bool, len(list.Items))

	for _, machine := range list.Items {
		uid := string(machine.GetUID())
		if uid == "" || owners[uid] || !t.ownsCaptureMachine(&machine) {
			return nil, errors.New("infrastructure machine does not belong to the owned live workload")
		}

		owners[uid] = true
	}

	return owners, nil
}

func (t *target) ownsCaptureMachine(machine *unstructured.Unstructured) bool {
	return machine.GetNamespace() == t.namespace && machine.GetDeletionTimestamp() == nil &&
		machine.GetLabels()["cluster.x-k8s.io/cluster-name"] == t.workload
}

func fencedDisks(
	expected map[string]bool,
	diskRoot string,
	inventory *agentv1.SnapshotInventory,
) ([]create.VMDisk, error) {
	if len(expected) == 0 || !filepath.IsAbs(diskRoot) || filepath.Clean(diskRoot) != diskRoot || diskRoot == "/" {
		return nil, errors.New("exact workload disk scope is required")
	}

	disks := make([]create.VMDisk, 0, len(inventory.GetDisks()))
	roots := make(map[string]bool, len(expected))
	paths := make(map[string]bool, len(inventory.GetDisks()))

	for _, disk := range inventory.GetDisks() {
		uid := disk.GetOwner().GetUid()
		path := disk.GetPath()

		if err := checkCaptureDisk(disk, diskRoot, expected[uid], roots[uid], paths[path]); err != nil {
			return nil, err
		}

		paths[path] = true
		roots[uid] = roots[uid] || disk.GetRoot()

		disks = append(disks, create.VMDisk{Machine: uid, Source: path, Root: disk.GetRoot()})
	}

	for uid := range expected {
		if !roots[uid] {
			return nil, fmt.Errorf("missing root disk for infrastructure machine %s", uid)
		}
	}

	slices.SortFunc(disks, func(a, b create.VMDisk) int { return strings.Compare(a.Source, b.Source) })

	return disks, nil
}

func checkCaptureDisk(disk *agentv1.SnapshotDisk, root string, owned, hasRoot, duplicate bool) error {
	path := disk.GetPath()
	if !owned || !disk.GetAttached() || duplicate || !withinDiskRoot(root, path) {
		return fmt.Errorf("disk does not belong to the exact attached workload inventory: %s", path)
	}

	if disk.GetRoot() && (hasRoot || !strings.EqualFold(filepath.Ext(path), ".qcow2")) {
		return fmt.Errorf("ambiguous root disk for infrastructure machine %s", disk.GetOwner().GetUid())
	}

	return nil
}

func withinDiskRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)

	return err == nil && rel != "." && filepath.IsLocal(rel) &&
		filepath.IsAbs(path) && filepath.Clean(path) == path
}
