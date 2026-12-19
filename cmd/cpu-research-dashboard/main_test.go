package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardPairedDataAndMissing(t *testing.T) {
	p2, p4 := t.TempDir(), t.TempDir()
	a := `{"experiment_id":"run<1>","workload_type":"cpu","qos_class":"best","workload_exit_code":0,"workload_logs":"cpu 11854 120.02 453.95 0.14 98.76 26.10","baseline_cgroup":{"cpu_stat":"usage_usec 10\nthrottled_usec 20\nnr_periods 10\nnr_throttled 1"},"final_cgroup":{"cpu_stat":"usage_usec 30\nthrottled_usec 30\nnr_periods 30\nnr_throttled 6"}}`

	b := `{"experiment_id":"run2","workload_type":"cpu","test_config":{"name":"heavy","limit":"500m"},"workload_exit_code":1}`
	for p, data := range map[string]string{filepath.Join(p2, "a.json"): a, filepath.Join(p4, "b.json"): b} {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := run([]string{"--phase2-dir", p2, "--phase4-dir", p4}, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"run&lt;1&gt;", "98.76", "25.0%", "Phase 4", statusUnavailable, "width:100.00%"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}

	if strings.Contains(out.String(), "ZgotmplZ") {
		t.Fatal("unsafe CSS")
	}
}

func TestDashboardRejectsPartialSnapshotsWithoutOutput(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"run","workload_type":"cpu","test_config":{"name":"heavy","limit":"500m"},"baseline_cgroup":{"nr_periods":1}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--phase4-dir", dir}, &out); err == nil || out.Len() != 0 {
		t.Fatal("partial evidence accepted")
	}
}
