package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCostModelExplicitReference(t *testing.T) {
	dir := t.TempDir()

	rows := map[string]string{
		"cpu-bound-no-throttle-1.json":    `{"experiment_id":"reference","test_config":{"name":"no-throttle","limit":"4000m"},"workload_exit_code":0,"baseline_cgroup":{"nr_periods":10,"nr_throttled":1},"final_cgroup":{"nr_periods":30,"nr_throttled":1},"performance":{"bogo_ops_per_sec_real":100}}`,
		"cpu-bound-heavy-throttle-2.json": `{"experiment_id":"limited","test_config":{"name":"heavy","limit":"500m"},"workload_exit_code":0,"baseline_cgroup":{"nr_periods":10,"nr_throttled":1},"final_cgroup":{"nr_periods":30,"nr_throttled":11},"performance":{"bogo_ops_per_sec_real":80}}`,
	}
	for name, data := range rows {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := run([]string{"--evidence-dir", dir, "--reference", "reference", "--nodes", "2", "--hourly-node-cost", "1", "--baseline-rps", "10", "--revenue-per-request", "0.1"}, &out); err != nil {
		t.Fatal(err)
	}

	var got model
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Scenarios) != 2 || got.MonthlyClusterCost != 1460 {
		t.Fatalf("%+v", got)
	}

	for _, r := range got.Scenarios {
		if r.ID == "reference" && (r.ConfiguredLimit != "4000m" || r.ThrottleRatio != 0) {
			t.Fatalf("%+v", r)
		}

		if r.ID == "limited" &&
			(r.ThrottleRatio != .5 || r.Exposure != 730 || r.RevenueChange == nil || *r.RevenueChange >= 0) {
			t.Fatalf("%+v", r)
		}
	}
}

func TestCostRejectsIncompleteEvidence(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cpu-bound-heavy-throttle-1.json")

	data := `{"experiment_id":"x","test_config":{"name":"heavy","limit":"500m"},"workload_exit_code":0,"baseline_cgroup":{"nr_periods":10},"final_cgroup":{"nr_periods":20},"performance":{"bogo_ops_per_sec_real":80}}`
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--evidence-dir", dir, "--reference", "x", "--nodes", "2", "--hourly-node-cost", "1"}, &out); err == nil ||
		out.Len() != 0 {
		t.Fatal("incomplete evidence accepted")
	}
}
