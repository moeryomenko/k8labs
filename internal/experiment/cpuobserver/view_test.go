package cpuobserver

import (
	"context"
	"testing"
)

func TestKubernetesViewBindsSnapshotIdentity(t *testing.T) {
	root, p, want := podFixture(t)
	id := SnapshotIdentity{RunID: want.RunID, BlockID: 1, CellID: want.CellID, Node: "worker-a", PodUID: want.UID, SchedulerParameters: map[string]string{"mode": "cfs"}}
	source := map[string]SnapshotIdentity{want.UID: id}
	view, err := KubernetesView(context.Background(), clientFor(p), root, "cpu-limits", "worker-a", []ExpectedPod{want}, source)
	if err != nil {
		t.Fatal(err)
	}
	id.SchedulerParameters["mode"] = "changed"
	if view.Snapshots[want.UID].SchedulerParameters["mode"] != "cfs" {
		t.Fatal("snapshot metadata aliased")
	}
	id.CellID = "other"
	source[want.UID] = id
	if _, err = KubernetesView(context.Background(), clientFor(p), root, "cpu-limits", "worker-a", []ExpectedPod{want}, source); err == nil {
		t.Fatal("mismatched identity accepted")
	}
}
