package cpuobserver

import (
	"context"
	"testing"
)

func TestKubernetesViewBindsSnapshotIdentity(t *testing.T) {
	root, p, want := podFixture(t)
	id := SnapshotIdentity{
		RunID:               want.RunID,
		BlockID:             1,
		CellID:              want.CellID,
		Node:                workerNameA,
		PodUID:              want.UID,
		SchedulerParameters: map[string]string{"mode": cfsLabel},
	}
	source := map[string]SnapshotIdentity{want.UID: id}

	view, err := KubernetesView(
		context.Background(),
		clientFor(p),
		root,
		cpuLimitsLabel,
		workerNameA,
		[]ExpectedPod{want},
		source,
	)
	if err != nil {
		t.Fatal(err)
	}

	id.SchedulerParameters["mode"] = "changed"
	if view.Snapshots[want.UID].SchedulerParameters["mode"] != cfsLabel {
		t.Fatal("snapshot metadata aliased")
	}

	id.CellID = otherLabel

	source[want.UID] = id
	if _, err = KubernetesView(context.Background(), clientFor(p), root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}, source); err == nil {
		t.Fatal("mismatched identity accepted")
	}
}
