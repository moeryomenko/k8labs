package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportPairedEvidence(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"run|1","test_config":{"name":"cpu<stress>","request":"100m","limit":"500m"},"workload_exit_code":0,"duration_seconds":10,"baseline_cgroup":{"nr_periods":10,"nr_throttled":1,"throttled_usec":20,"usage_usec":100},"final_cgroup":{"nr_periods":30,"nr_throttled":11,"throttled_usec":1000020,"usage_usec":2000100},"performance":{"bogo_ops_per_sec_real":80}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "throttling-summary.json"), []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := report(dir, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`run\|1`, `cpu&lt;stress&gt;`, `10/20`, `1.000`, `2.000`, `80.00`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestReportRejectsOneSidedAndReset(t *testing.T) {
	for _, suffix := range []string{`"baseline_cgroup":{"nr_periods":10}`, `"baseline_cgroup":{"nr_periods":10,"nr_throttled":1,"throttled_usec":20,"usage_usec":100},"final_cgroup":{"nr_periods":9,"nr_throttled":1,"throttled_usec":20,"usage_usec":100}`} {
		dir := t.TempDir()

		data := `{"experiment_id":"run","test_config":{"name":"cpu","request":"100m","limit":"500m"},` + suffix + `}`
		if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := report(dir, &out); err == nil || out.Len() != 0 {
			t.Fatal("bad evidence accepted")
		}
	}
}
