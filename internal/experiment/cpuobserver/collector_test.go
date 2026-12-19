package cpuobserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func fixture(t *testing.T) (string, []Target) {
	t.Helper()
	root := t.TempDir()

	dir := filepath.Join(root, "kubepods.slice", "poduid", "app.scope")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		valueCpuStat:       snapshotCPUStat,
		valueCpuWeight:     snapshotCPUWeight,
		valueCpuMax:        snapshotCPUMax,
		valueMemoryCurrent: snapshotMemoryCurrent,
		"memory.stat":      "inactive_file 24\n",
		valueCpuPressure:   "some avg10=0.00 total=2500000\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	inventory := `{"pods":[{"uid":"pod-uid-1","namespace":"cpu-limits","pod":"quote\"pod","qos":"Burstable","cell_id":"cell\none","containers":[{"name":"app\\main","cgroups":{"container_leaf":"kubepods.slice/poduid/app.scope"}}]}]}`

	targets, err := ParseFixture([]byte(inventory))
	if err != nil {
		t.Fatal(err)
	}

	return root, targets
}

func TestRenderFixtureAndEscapedLabels(t *testing.T) {
	root, targets := fixture(t)

	text, err := Render(root, targets, workerNameA)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`# TYPE container_cpu_usage_seconds_total counter`, `pod="quote\"pod"`, `container="app\\main"`, `cell_id="cell\none"`, ` 1.5` + "\n", ` 1000` + "\n", ` 2.5` + "\n", ` 50000` + "\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
}

func TestMissingCountersDoNotBecomeZero(t *testing.T) {
	root, targets := fixture(t)

	dir := filepath.Join(root, targets[0].Path)
	if err := os.WriteFile(filepath.Join(dir, valueCpuStat), []byte("usage_usec 500000\nnr_periods 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, valueCpuMax), []byte("max 100000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(dir, "memory.stat")); err != nil {
		t.Fatal(err)
	}

	text, err := Render(root, targets, "node")
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"container_cpu_cfs_throttled_periods_total{", "container_cpu_cfs_throttled_seconds_total{", "k8labs_cgroup_cpu_max_quota{", "container_memory_working_set_bytes{"} {
		if strings.Contains(text, name) {
			t.Fatalf("fabricated %s", name)
		}
	}
}

func TestRejectUnsafePathsAndMalformedInventory(t *testing.T) {
	for _, raw := range []string{`{"pods":[],"pods":[]}`, `{"pods":[]} garbage`, `{"pods":[{"uid":"u","containers":[{"name":"x","cgroups":{"container_leaf":"../outside"}}]}]}`, `{"pods":[{"uid":"u","containers":[{"name":"x","cgroups":[{"level":"leaf","path":"a"},{"level":"leaf","path":"b"}]}]}]}`} {
		if _, err := ParseFixture([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}

	for _, kind := range []string{"symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			root, targets := fixture(t)

			p := filepath.Join(root, targets[0].Path, valueCpuStat)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}

			var err error
			if kind == "fifo" {
				err = unix.Mkfifo(p, 0o600)
			} else {
				err = os.Symlink(filepath.Join(t.TempDir(), "outside"), p)
			}

			if err != nil {
				t.Fatal(err)
			}

			if text, err := Render(root, targets, "node"); err == nil || text != "" {
				t.Fatal("unsafe file accepted")
			}
		})
	}
}

func TestCgroupsForUIDIsScopedAndRooted(t *testing.T) {
	root, targets := fixture(t)

	found, err := CgroupsForUID(root, "pod-uid-1", targets)
	if err != nil || len(found) != 1 || found[0].Path != targets[0].Path {
		t.Fatalf("%+v %v", found, err)
	}

	other, err := CgroupsForUID(root, "unknown-uid", targets)
	if err != nil || len(other) != 0 {
		t.Fatalf("unexpected unrelated target: %v %v", other, err)
	}

	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(root, targets[0].Path), alias); err != nil {
		t.Fatal(err)
	}

	targets[0].Path = "alias"
	if _, err = CgroupsForUID(root, "pod-uid-1", targets); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestRenderMissingTargetFails(t *testing.T) {
	root, targets := fixture(t)

	targets[0].Path = "missing"
	if text, err := Render(root, targets, "node"); err == nil || text != "" {
		t.Fatal("missing target was accepted")
	}
}
