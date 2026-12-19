package main

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChartsAndFreshPublication(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"run<&","workload_type":"cpu-bound","qos_class":"guaranteed","workload_exit_code":0,"workload_logs":"cpu 11854 120.02 453.95 0.14 98.76 26.10","baseline_cgroup":{"cpu_stat":"nr_periods 10\nnr_throttled 2"},"final_cgroup":{"cpu_stat":"nr_periods 30\nnr_throttled 7"}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "charts")

	var log bytes.Buffer
	if err := run([]string{"--evidence-dir", dir, "--output-dir", out}, &log); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"cpu-bound-throughput.svg", "cpu-bound-cpu-time.svg", "cpu-bound-throttling.svg"} {
		raw, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}

		var doc struct{ XMLName xml.Name }
		if err = xml.Unmarshal(raw, &doc); err != nil || doc.XMLName.Local != "svg" {
			t.Fatalf("invalid SVG %s: %v", name, err)
		}

		if !strings.Contains(string(raw), `run&lt;&amp;`) {
			t.Fatal("identity not escaped")
		}
	}

	if err := run([]string{"--evidence-dir", dir, "--output-dir", out}, &log); err == nil {
		t.Fatal("existing output overwritten")
	}
}

func TestChartsRejectIncompleteCounters(t *testing.T) {
	dir := t.TempDir()

	data := `{"experiment_id":"run","workload_type":"cpu-bound","qos_class":"best","baseline_cgroup":{"cpu_stat":"nr_periods 10"},"final_cgroup":{"cpu_stat":"nr_periods 20"}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := charts(dir); err == nil {
		t.Fatal("missing counter accepted")
	}
}

func TestChartRowsAreSeparateAndMissingExplicit(t *testing.T) {
	points := make([]point, 6)
	for i := range points {
		points[i] = point{label: "guaranteed / a-very-long-run-identifier-2026-123456", value: float64(i + 1)}
	}

	points[2].missing = true

	raw := string(svg("CPU time", "seconds", points, true))
	for _, want := range []string{`height="483"`, `y="110"`, `y="168"`, `NOT MEASURED`, `blue: user CPU, orange: system CPU`, `a-very-long-run-identifier-2026-123456`, `...er-2026-123456`, `seconds`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in %s", want, raw)
		}
	}

	if strings.Count(raw, `<text x="30" y=`) != 8 {
		t.Fatal("expected title, subtitle and six separate labels")
	}
}
