package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAllReportsLabelUnqualifiedInputs(t *testing.T) {
	dir := t.TempDir()
	row := `{"qualification":"UNQUALIFIED","experiment_id":"exp","workload_name":"cpu-bound-guaranteed","workload_type":"cpu-bound","qos_class":"guaranteed","duration_seconds":1,"workload_exit_code":0,"workload_logs":"","baseline_node_cpu":{"user":1},"final_node_cpu":{"user":2},"baseline_cgroup":{"cpu_stat":"usage_usec 1\nnr_periods 1\nnr_throttled 0\nthrottled_usec 0\n","cpu_max":"max 100000"},"final_cgroup":{"cpu_stat":"usage_usec 2\nnr_periods 2\nnr_throttled 1\nthrottled_usec 1\n","cpu_max":"max 100000"},"cgroup_samples":[{"timestamp":"2026-01-01T00:00:00Z","cpu_stat":"usage_usec 1\nnr_periods 1\nnr_throttled 0\nthrottled_usec 0\n","cpu_max":"max 100000","cpu_weight":"100"},{"timestamp":"2026-01-01T00:00:01Z","cpu_stat":"usage_usec 2\nnr_periods 2\nnr_throttled 1\nthrottled_usec 1\n","cpu_max":"max 100000","cpu_weight":"100"}]}`

	path := filepath.Join(dir, "exp.json")
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}

	summary := filepath.Join(dir, summaryJsonFile)
	if err := os.WriteFile(summary, []byte("["+row+"]"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		run  func(*bytes.Buffer) error
	}{{"report", func(b *bytes.Buffer) error { return report(dir, b) }}, {"quick", func(b *bytes.Buffer) error { return quickReport(summary, b) }}, {"throttle", func(b *bytes.Buffer) error { return throttleReport(dir, b) }}, {"dashboard", func(b *bytes.Buffer) error { return dashboard(dir, b) }}, {"guide", func(b *bytes.Buffer) error { return guide(dir, b) }}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := tt.run(&out); err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(out.String(), "UNQUALIFIED") {
				t.Fatal("qualification omitted")
			}
		})
	}

	other := strings.Replace(row, `"qualification":"UNQUALIFIED",`, "", 1)
	if err := os.WriteFile(filepath.Join(dir, "historical.json"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}

	var mixed bytes.Buffer
	if err := dashboard(dir, &mixed); err == nil || mixed.Len() != 0 {
		t.Fatal("aggregated fixture with historical evidence")
	}
}
