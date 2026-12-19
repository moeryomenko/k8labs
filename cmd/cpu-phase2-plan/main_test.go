package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPlanHistoricalWorkloads(t *testing.T) {
	root := filepath.Join("..", "..", "research", "cpu-limits", "phase2", "workloads")

	ws, err := plan(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(ws) != 6 {
		t.Fatalf("got %d", len(ws))
	}

	for _, w := range ws {
		if w.Name == workloadCpuBoundBurstable {
			if w.Requests["cpu"] != "500m" || w.Limits["cpu"] != "2" || len(w.ManifestSHA256) != 64 {
				t.Fatal(w)
			}

			return
		}
	}

	t.Fatal("missing burstable")
}

func TestPlanRejectsUnknownDuplicateAndSymlink(t *testing.T) {
	root := filepath.Join("..", "..", "research", "cpu-limits", "phase2", "workloads")
	for _, names := range [][]string{{"../escape"}, {workloadCpuBoundBurstable, workloadCpuBoundBurstable}, {"contention-scenario"}} {
		if _, err := plan(root, names); err == nil {
			t.Fatalf("accepted %v", names)
		}
	}

	d := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "cpu-bound-burstable.yaml"), filepath.Join(d, "cpu-bound-burstable.yaml")); err != nil {
		t.Fatal(err)
	}

	if _, err := plan(d, []string{workloadCpuBoundBurstable}); err == nil {
		t.Fatal("accepted symlink")
	}

	if err := os.WriteFile(filepath.Join(d, "cpu-bound-guaranteed.yaml"), []byte("kind: Pod\nkind: Pod\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := plan(d, []string{"cpu-bound-guaranteed"}); err == nil {
		t.Fatal("accepted duplicate YAML keys")
	}

	if err := run([]string{"--live"}, &bytes.Buffer{}); err == nil {
		t.Fatal("live operation accepted")
	}
}
