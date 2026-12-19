package cpuplot

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
)

func TestSyntheticFiguresAreDeterministicAndHonest(t *testing.T) {
	artifacts, err := syntheticgen.CPUArtifacts()
	if err != nil {
		t.Fatal(err)
	}

	raw := artifacts["analysis/summary.json"]

	first, err := Figures(raw)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Figures(raw)
	if err != nil {
		t.Fatal(err)
	}

	if len(first) != 7 {
		t.Fatalf("got %d figures", len(first))
	}

	for name, data := range first {
		if !bytes.Equal(data, second[name]) {
			t.Fatalf("%s is nondeterministic", name)
		}

		var doc struct{ XMLName xml.Name }
		if err = xml.Unmarshal(data, &doc); err != nil || doc.XMLName.Local != "svg" {
			t.Fatalf("%s: %v", name, err)
		}

		if !bytes.Contains(data, []byte("UNQUALIFIED INPUT")) || bytes.Contains(data, []byte("NaN")) {
			t.Fatalf("%s lacks qualification or has invalid value", name)
		}
	}

	if !bytes.Contains(first["performance-heatmap.svg"], []byte("scaled within each workload")) {
		t.Fatal("missing heatmap")
	}

	if !bytes.Contains(first["latency-cdf.svg"], []byte("NOT MEASURED")) {
		t.Fatal("p99 values treated as raw latency samples")
	}
}

func TestFiguresRenderAvailableDataAndEscapeLabels(t *testing.T) {
	raw := []byte(
		`{"phase":"pilot","cells":[{"run_id":"run","block_id":"b1","cell_id":"cpu-<&","workload":"cpu-bound","policy":"fit","condition":"solo","throughput":10,"cpu_usage_seconds":4,"throttled_period_ratio":0.2,"throttled_time_seconds":0.5,"latency_samples_ms":[1,2],"cgroup_parameters":{"cpu.max.quota":"100000"}}],"trace_rows":[{"run_id":"run","block":"b1","cell_id":"cpu-<&","event":"runqueue_delay","ts_ns":100,"latency_ns":30}]}`,
	)

	figures, err := Figures(raw)
	if err != nil {
		t.Fatal(err)
	}

	for name, marker := range map[string]string{"cpu-quota-scatter.svg": "<circle", "throttling-bars.svg": "orange", "latency-cdf.svg": "<polyline", "runqueue-histogram.svg": "<rect", "timeline.svg": "<line", "cgroup-parameter-map.svg": "cpu-&lt;&amp;"} {
		if !strings.Contains(string(figures[name]), marker) {
			t.Fatalf("%s lacks %q", name, marker)
		}
	}
}

func TestRejectsDuplicateAndInvalidEvidence(t *testing.T) {
	for _, raw := range []string{`null`, `{"cells":[],"cells":[]}`, `{"phase":"other"}`, `{"cells":[{"block_id":"b","cell_id":"c","workload":"w","policy":"p","condition":"s","throttled_period_ratio":2}]}`} {
		if _, err := Figures([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestMixedMissingObservationsRemainExplicit(t *testing.T) {
	raw := []byte(
		`{"cells":[{"block_id":"b1","cell_id":"one","workload":"cpu","policy":"fit","condition":"solo","throttled_period_ratio":0.2},{"block_id":"b1","cell_id":"two","workload":"cpu","policy":"fit","condition":"solo"}],"cgroup_mode":[{"label":"known","value":1},{"label":"missing"}]}`,
	)

	figures, err := Figures(raw)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(figures["throttling-bars.svg"], []byte("ratio unavailable")) ||
		!bytes.Contains(figures["throttling-bars.svg"], []byte("two")) {
		t.Fatal("missing cell hidden")
	}

	if !bytes.Contains(figures["cgroup-mode.svg"], []byte("NOT MEASURED")) {
		t.Fatal("missing optional value hidden")
	}
}
