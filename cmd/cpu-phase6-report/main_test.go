package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPairedObservationsAndMissingRatio(t *testing.T) {
	dir := t.TempDir()

	rows := map[string]string{
		"cpu-bound-heavy-throttle-1.json": `{"experiment_id":"run1","test_config":{"name":"heavy","limit":"500m"},"baseline_cgroup":{"usage_usec":10,"throttled_usec":20,"nr_periods":10,"nr_throttled":1},"final_cgroup":{"usage_usec":30,"throttled_usec":30,"nr_periods":30,"nr_throttled":6},"performance":{"bogo_ops_per_sec_real":80}}`,
		"cpu-bound-no-throttle-2.json":    `{"experiment_id":"run2","test_config":{"name":"quiet","limit":"4000m"},"baseline_cgroup":{"usage_usec":10,"throttled_usec":0,"nr_periods":10,"nr_throttled":1},"final_cgroup":{"usage_usec":20,"throttled_usec":0,"nr_periods":10,"nr_throttled":1}}`,
	}
	for name, data := range rows {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := run([]string{"--evidence-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}

	var got report
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Runs) != 2 || got.Runs[0].Ratio == nil || *got.Runs[0].Ratio != .25 || got.Runs[1].Ratio != nil ||
		!strings.Contains(got.Qualification, "BPF events") {
		t.Fatalf("%+v", got)
	}
}

func TestRejectsCounterResetWithoutOutput(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"run","test_config":{"name":"heavy","limit":"500m"},"baseline_cgroup":{"usage_usec":10,"throttled_usec":20,"nr_periods":10,"nr_throttled":1},"final_cgroup":{"usage_usec":9,"throttled_usec":20,"nr_periods":20,"nr_throttled":1}}`
	if err := os.WriteFile(filepath.Join(dir, "cpu-bound-heavy-throttle-1.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--evidence-dir", dir}, &out); err == nil || out.Len() != 0 {
		t.Fatal("reset accepted")
	}
}
