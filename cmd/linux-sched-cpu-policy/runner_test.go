package main

import (
	"os"
	"strings"
	"testing"
)

func TestQuotaRunnerWiring(t *testing.T) {
	files := map[string][]string{
		"../../research/linux-sched/experiments/lib.sh": {
			"block_id,scheduler,workload,metric,value,direction,policy",
			`local policy="${8:-}"`,
			"frozen_quota_for()",
			"frozen-quotas.yaml",
			`die "no frozen quota manifest`,
		},
		"../../research/linux-sched/experiments/run-block.sh": {
			`LINUX_SCHED_CPU_LIMIT="$(frozen_quota_for "$scenario")"`,
			`die "no frozen quota for ${scenario}"`,
			"policies=(unlimited limited)",
			`for policy in "${policies[@]}"`,
			`run_block "$SCENARIO_NAME" "$arm" "$b" "$raw_dir" "$policy"`,
			`"policies":"%s"`,
			"quota-calibrate)",
			"cmd_quota_calibrate()",
			"cmd/linux-sched-quota-calibration",
			"calibration.csv",
			"calibration-update",
			"cmd/linux-sched-cgroup-stats",
		},
		"../../research/linux-sched/capture/capture-block.sh": {
			"cmd/linux-sched-cpu-policy",
			"--policy",
			"LINUX_SCHED_CPU_POLICY",
			"--cpu-stat-before",
			"--cpu-stat-after",
		},
	}
	for path, required := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		for _, text := range required {
			if !strings.Contains(string(data), text) {
				t.Errorf("%s: missing %q", path, text)
			}
		}
	}
}

func TestBandwidthFlagIsGuarded(t *testing.T) {
	lib, err := os.ReadFile("../../research/linux-sched/experiments/lib.sh")
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range []string{"kernel_cgroup_bw_supported()", "bpftool btf dump", "cgroup_set_bandwidth"} {
		if !strings.Contains(string(lib), v) {
			t.Errorf("missing probe %q", v)
		}
	}

	b, err := os.ReadFile("../../research/linux-sched/experiments/run-block.sh")
	if err != nil {
		t.Fatal(err)
	}

	runner := string(b)

	_, branch, ok := strings.Cut(runner, "scx_lavd|scx_mavd)")
	if !ok {
		t.Fatal("missing supported arms")
	}

	branch, _, _ = strings.Cut(branch, ";;")
	for _, v := range []string{"kernel_cgroup_bw_supported", "bw_args+=(--enable-cpu-bw)"} {
		if !strings.Contains(branch, v) {
			t.Errorf("missing guard %q", v)
		}
	}

	_, branch, ok = strings.Cut(runner, "scx_bpfland|scx_mlfq)")
	if !ok {
		t.Fatal("missing unsupported arms")
	}

	branch, _, _ = strings.Cut(branch, ";;")
	if strings.Contains(branch, "--enable-cpu-bw") {
		t.Fatal("unsupported arm receives bandwidth flag")
	}
}
