package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShuffleGolden(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"shuffle", "--seed", "20261015", "--arms", "eevdf scx_bpfland scx_lavd scx_mavd scx_mlfq scx_nitosis"}, &out); err != nil ||
		out.String() != "scx_lavd eevdf scx_mlfq scx_mavd scx_nitosis scx_bpfland\n" {
		t.Fatal(out.String(), err)
	}
}

func TestQuotaAndCalibration(t *testing.T) {
	dir := t.TempDir()

	quota := filepath.Join(dir, "quota.yaml")
	if err := os.WriteFile(quota, []byte("quotas:\n  - workload: http\n    cpu_limit: 750m\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"quota-get", fileFlag, quota, workloadFlag, httpProtocol}, &out); err != nil ||
		out.String() != "750m\n" {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{"quota-get", fileFlag, quota, workloadFlag, "missing"}, &out); err == nil {
		t.Fatal("accepted missing")
	}

	p := filepath.Join(dir, "cal.csv")
	for _, args := range [][]string{{httpProtocol, "750m", "0.1"}, {"postgres", "1", "0.2"}, {httpProtocol, "500m", "0.3"}} {
		if err := run([]string{"calibration-update", fileFlag, p, workloadFlag, args[0], "--limit", args[1], "--ratio", args[2]}, &out); err != nil {
			t.Fatal(err)
		}
	}

	data, err := os.ReadFile(p)
	if err != nil || strings.Count(string(data), "http,") != 1 || !strings.Contains(string(data), "http,500m,0.3,true") {
		t.Fatal(string(data), err)
	}

	if err := run([]string{"calibration-update", fileFlag, p, workloadFlag, httpProtocol, "--limit", "1", "--ratio", "NaN"}, &out); err == nil {
		t.Fatal("accepted NaN")
	}
}
