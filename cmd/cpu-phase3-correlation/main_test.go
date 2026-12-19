package main

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComparisonUsesPairedEvidenceAndLabelsBPF(t *testing.T) {
	evidence := t.TempDir()
	traces := t.TempDir()

	data := `{"experiment_id":"run-1","workload_type":"cpu|bound","qos_class":"best","duration_seconds":10,"workload_exit_code":0,"baseline_cgroup":{"cpu_stat":"usage_usec 10\nthrottled_usec 20\nnr_periods 10\nnr_throttled 1"},"final_cgroup":{"cpu_stat":"usage_usec 2000010\nthrottled_usec 1000020\nnr_periods 30\nnr_throttled 6"}}`
	if err := os.WriteFile(filepath.Join(evidence, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(traces, "run-1-bpf.json"), []byte(`{"throttle":{"total_events":5,"avg_duration_us":10},"latency":{"avg_latency_us":4}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "report")

	var log bytes.Buffer
	if err := run([]string{"--evidence-dir", evidence, "--bpf-dir", traces, "--output-dir", out}, &log); err != nil {
		t.Fatal(err)
	}

	report, err := os.ReadFile(filepath.Join(out, "analysis-report.md"))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`cpu\|bound`, `2.000`, `1.000`, `0.250`, `unqualified`, `10.000`, `4.000`} {
		if !strings.Contains(string(report), want) {
			t.Fatalf("missing %q in %s", want, report)
		}
	}

	plot, err := os.ReadFile(filepath.Join(out, "throttled-periods.svg"))
	if err != nil {
		t.Fatal(err)
	}

	var doc struct{ XMLName xml.Name }
	if err = xml.Unmarshal(plot, &doc); err != nil || doc.XMLName.Local != "svg" {
		t.Fatal(err)
	}

	if err = run([]string{"--evidence-dir", evidence, "--bpf-dir", traces, "--output-dir", out}, &log); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestRejectsUnsafeIdentityAndMissingCounters(t *testing.T) {
	for _, data := range []string{`{"experiment_id":"../bad","workload_type":"cpu","qos_class":"best"}`, `{"experiment_id":"safe","workload_type":"cpu","qos_class":"best","baseline_cgroup":{"cpu_stat":"nr_periods 1"},"final_cgroup":{"cpu_stat":"nr_periods 2"}}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := read(dir, ""); err == nil {
			t.Fatal("invalid evidence accepted")
		}
	}
}
