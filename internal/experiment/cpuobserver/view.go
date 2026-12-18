package cpuobserver

import (
	"context"
	"errors"

	"k8s.io/client-go/kubernetes"
)

// KubernetesView binds a fresh Kubernetes target list to runner-supplied
// snapshot identities. The caller must provide identities from its own durable
// operation state and separately fence Pod replacement and capture continuity.
func KubernetesView(ctx context.Context, client kubernetes.Interface, root, namespace, node string, expected []ExpectedPod, identities map[string]SnapshotIdentity) (InventoryView, error) {
	var zero InventoryView
	if len(identities) != len(expected) {
		return zero, errors.New("snapshot identity set does not match expected Pods")
	}
	copies := make(map[string]SnapshotIdentity, len(identities))
	for _, p := range expected {
		id, ok := identities[p.UID]
		if !ok || id.PodUID != p.UID || id.RunID != p.RunID || id.CellID != p.CellID || id.Node != node || id.BlockID < 1 {
			return zero, errors.New("snapshot identity does not match expected Pod")
		}
		parameters := make(map[string]string, len(id.SchedulerParameters))
		for key, value := range id.SchedulerParameters {
			parameters[key] = value
		}
		id.SchedulerParameters = parameters
		copies[p.UID] = id
	}
	targets, err := KubernetesTargets(ctx, client, root, namespace, node, expected)
	if err != nil {
		return zero, err
	}
	return InventoryView{Targets: targets, Snapshots: copies}, nil
}
