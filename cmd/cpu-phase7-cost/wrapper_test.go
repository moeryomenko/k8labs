package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWrapperFreshOutput(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"reference","test_config":{"name":"no-throttle","limit":"4000m"},"workload_exit_code":0,"baseline_cgroup":{"nr_periods":10,"nr_throttled":1},"final_cgroup":{"nr_periods":30,"nr_throttled":1},"performance":{"bogo_ops_per_sec_real":100}}`
	if err := os.WriteFile(filepath.Join(dir, "cpu-bound-no-throttle-1.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "cost.json")

	script, err := filepath.Abs("../../research/cpu-limits/phase7/7.8-cost-analysis/calculate-tco.sh")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("PHASE7_EVIDENCE_DIR", dir)
	t.Setenv("PHASE7_REFERENCE_RUN", "reference")
	t.Setenv("PHASE7_NODE_COUNT", "2")
	t.Setenv("PHASE7_HOURLY_NODE_COST", "1")
	t.Setenv("PHASE7_COST_OUTPUT", out)
	t.Setenv("PHASE7_BASELINE_RPS", "")
	t.Setenv("PHASE7_REVENUE_PER_REQUEST", "")

	call := func() error { cmd := exec.Command("bash", script); return cmd.Run() }
	if err = call(); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(before), `"reference_run": "reference"`) {
		t.Fatal("wrong artifact")
	}

	if err = call(); err == nil {
		t.Fatal("overwrote output")
	}

	after, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("existing output changed")
	}
}
