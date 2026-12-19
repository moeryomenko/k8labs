package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReport(t *testing.T) {
	dir := t.TempDir()

	data := `{"workload_type":"cpu-bound","qos_class":"guaranteed","experiment_id":"one","duration_seconds":12,"workload_exit_code":0,"workload_logs":"cpu 11854 120.02 453.95 0.14 98.76 26.10","baseline_node_cpu":{"user":10},"final_node_cpu":{"user":15}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := report(dir, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"CPU-BOUND Workload", "Experiment: one", "Ops/s (real): 98.76", "user: 5"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestRejectInvalidEvidenceWithoutOutput(t *testing.T) {
	for _, data := range []string{`{}`, `{"workload_type":"cpu","qos_class":"guaranteed","experiment_id":"x","baseline_node_cpu":{"user":10},"final_node_cpu":{"user":2}}`, `{"workload_type":"cpu","qos_class":"guaranteed","experiment_id":"x","baseline_node_cpu":{"user":10}}`, `{"workload_type":"cpu","qos_class":"guaranteed","experiment_id":"x","final_node_cpu":{"user":10}}`, `bad`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := report(dir, &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted %s", data)
		}
	}
}
