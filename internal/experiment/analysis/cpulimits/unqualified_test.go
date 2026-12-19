package cpulimits

import (
	"bytes"
	"encoding/csv"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This constructed fixture tests the historical CSV format; it is not evidence.
func TestUnqualifiedPilotSizing(t *testing.T) {
	dir := "../../../../testdata/migration/reference/synthetic/cpu-limits/pilot"

	var files [3]string

	for i, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		records, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		idx := -1

		for j, h := range records[0] {
			if h == syntheticField {
				idx = j
			}
		}

		if idx < 0 {
			t.Fatal("fixture lacks synthetic column")
		}

		for j := range records {
			records[j] = append(records[j][:idx], records[j][idx+1:]...)
		}

		var b bytes.Buffer

		w := csv.NewWriter(&b)
		if err := w.WriteAll(records); err != nil {
			t.Fatal(err)
		}

		files[i] = b.String()
	}

	join := func(b, m, c string) ([]Cell, error) {
		return JoinUnqualifiedPilot(strings.NewReader(b), strings.NewReader(m), strings.NewReader(c))
	}

	cells, err := join(files[0], files[1], files[2])
	if err != nil {
		t.Fatal(err)
	}

	result, err := SizeUnqualifiedPilot(cells)
	if err != nil {
		t.Fatal(err)
	}

	if result.Status != "UNQUALIFIED" || result.Admissible || result.Estimate.Status != "COMPLETE" ||
		len(result.Estimate.Scenarios) != 16 {
		t.Fatalf("unexpected result: %+v", result)
	}

	contrasts, err := AnalyzeUnqualifiedPilot(cells)
	if err != nil || len(contrasts) != 16 {
		t.Fatalf("descriptive analysis: %d contrasts, %v", len(contrasts), err)
	}

	for _, contrast := range contrasts {
		if contrast.Decision != "pilot descriptive" || contrast.PValue != nil || contrast.HolmRejected != nil ||
			contrast.HolmThreshold != nil {
			t.Fatalf("confirmatory decision in pilot: %+v", contrast)
		}
	}

	if _, err := Analyze(cells); err == nil {
		t.Fatal("unqualified rows reached confirmatory analysis")
	}

	mixed := append([]Cell(nil), cells...)
	changed := false

	for i := range mixed {
		if mixed[i].Workload == valueIoBound && mixed[i].Condition == modeSolo && mixed[i].Policy == fitLabel &&
			mixed[i].Latency != nil {
			mixed[i].Latency = nil
			changed = true

			break
		}
	}

	if !changed {
		t.Fatal("fixture lacks a latency cell")
	}

	if _, err := AnalyzeUnqualifiedPilot(mixed); err == nil {
		t.Fatal("mixed latency and throughput in contrast")
	}

	if _, err := SizeUnqualifiedPilot(mixed); err == nil {
		t.Fatal("mixed latency and throughput in sizing")
	}

	extreme := append([]Cell(nil), cells...)
	for i := range extreme {
		if extreme[i].Workload == "cpu-bound" && extreme[i].Condition == modeSolo {
			if extreme[i].Policy == fitLabel {
				extreme[i].Throughput = new(math.SmallestNonzeroFloat64)
			}

			if extreme[i].Policy == burstableLowProfile {
				extreme[i].Throughput = new(math.MaxFloat64)
			}
		}
	}

	if _, err := AnalyzeUnqualifiedPilot(extreme); err == nil {
		t.Fatal("nonfinite interval accepted")
	}

	if sizing, err := SizeUnqualifiedPilot(extreme); err != nil || sizing.Status != "UNQUALIFIED" {
		t.Fatalf("stable log sizing: %+v %v", sizing, err)
	}

	if _, err := SampleSizes(cells); err == nil {
		t.Fatal("unqualified rows reached synthetic sizing")
	}

	partial, err := SizeUnqualifiedPilot(cells[1:])
	if err != nil || partial.Estimate.Status != "INCOMPLETE" || partial.Admissible {
		t.Fatalf("partial block reported complete: %+v, %v", partial, err)
	}

	syntheticPartial := append([]Cell(nil), cells[1:]...)
	for i := range syntheticPartial {
		syntheticPartial[i].Synthetic = true
	}

	if result, err := SampleSizes(syntheticPartial); err != nil || result.Status != "FAIL" {
		t.Fatalf("partial synthetic block reported PASS: %+v, %v", result, err)
	}

	for _, bad := range []struct{ name, b, m, c string }{
		{"wrong phase", strings.Replace(files[0], ",pilot,", ",confirmatory,", 1), files[1], files[2]},
		{"unknown cell", strings.Replace(files[0], "solo-memory-bound-burstable-low", "unknown-cell", 1), files[1], files[2]},
		{"synthetic metadata", strings.Replace(files[0], "workload\n", "workload,synthetic\n", 1), files[1], files[2]},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if _, err := join(bad.b, bad.m, bad.c); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
}
