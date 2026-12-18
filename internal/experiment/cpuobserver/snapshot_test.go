package cpuobserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func snapshotFixture(t *testing.T) (string, SnapshotIdentity, []Target) {
	t.Helper()
	root := t.TempDir()
	base := Target{UID: "pod-uid-1", Namespace: "cpu-limits", Pod: "pod", QoS: "Burstable", CellID: "cell-1"}
	q := base
	q.Level = "qos_slice"
	q.Path = "kubepods.slice"
	p := base
	p.Level = "pod_slice"
	p.Path = "kubepods.slice/poduid"
	s := base
	s.Container = "app"
	s.Level = "container_scope"
	s.Path = "kubepods.slice/poduid/app.scope"
	targets := []Target{q, p, s}
	files := map[string]string{"cpu.weight": "200\n", "cpu.max": "50000 100000\n", "cpu.stat": "usage_usec 1500000\nnr_periods 12\nnr_throttled 3\nthrottled_usec 250000\n", "cpu.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=2500000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=1000\n", "memory.current": "1024\n", "memory.peak": "2048\n", "cgroup.type": "domain\n", "cgroup.controllers": "cpu memory\n"}
	for _, target := range targets {
		dir := filepath.Join(root, target.Path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := SnapshotIdentity{RunID: "run-1", BlockID: 1, CellID: "cell-1", Node: "worker-a", PodUID: base.UID, CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), SchedulerName: "cfs"}
	return root, id, targets
}
func TestCaptureCompleteHierarchy(t *testing.T) {
	root, id, targets := snapshotFixture(t)
	got, err := Capture(root, id, targets)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "cpu-limits-v1" || len(got.Levels) != 3 || got.Levels[2].CPUStat["usage_usec"] != 1500000 || got.Levels[2].CPUQuota == nil || *got.Levels[2].CPUQuota != 50000 || got.Levels[2].CPUPressure["full_total_usec"] != 1000 {
		t.Fatalf("unexpected snapshot %+v", got)
	}
}
func TestCaptureRejectsIncompleteHierarchy(t *testing.T) {
	root, id, targets := snapshotFixture(t)
	if err := os.Remove(filepath.Join(root, targets[2].Path, "memory.peak")); err != nil {
		t.Fatal(err)
	}
	if _, err := Capture(root, id, targets); err == nil {
		t.Fatal("missing file accepted")
	}
	root, id, targets = snapshotFixture(t)
	targets[2].Path = "outside.scope"
	if _, err := Capture(root, id, targets); err == nil {
		t.Fatal("scope outside pod accepted")
	}
	root, id, targets = snapshotFixture(t)
	targets[2].CellID = "other"
	if _, err := Capture(root, id, targets); err == nil {
		t.Fatal("wrong cell accepted")
	}
}
