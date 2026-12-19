package cpulimits

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

func TestSyntheticCampaignJoins108Cells(t *testing.T) {
	dir := "../../../../testdata/migration/reference/synthetic/cpu-limits/confirmatory"
	readers := make([]*os.File, 0, 3)

	for _, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
		f, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}

		t.Cleanup(func() { _ = f.Close() })

		readers = append(readers, f)
	}

	cells, e := Join(readers[0], readers[1], readers[2])
	if e != nil {
		t.Fatal(e)
	}

	if len(cells) != 108 {
		t.Fatalf("got %d cells", len(cells))
	}

	b, e := os.ReadFile("../../../../testdata/migration/reference/synthetic/cpu-limits/analysis/summary.json")
	if e != nil {
		t.Fatal(e)
	}

	var expected struct {
		Cells []struct {
			BlockID          string   `json:"block_id"`
			CellID           string   `json:"cell_id"`
			Throughput       *float64 `json:"throughput"`
			Latency          *float64 `json:"latency_p99_ms"`
			CPUUsage         *float64 `json:"cpu_usage_seconds"`
			ThrottledRatio   *float64 `json:"throttled_period_ratio"`
			ThrottledTime    *float64 `json:"throttled_time_seconds"`
			PSISome          *float64 `json:"psi_some_seconds"`
			PSIFull          *float64 `json:"psi_full_seconds"`
			QuotaUtilization *float64 `json:"quota_utilization"`
		} `json:"cells"`
	}
	if e = json.Unmarshal(b, &expected); e != nil {
		t.Fatal(e)
	}

	if len(expected.Cells) != len(cells) {
		t.Fatal("summary size mismatch")
	}

	equal := func(a, b *float64) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}

		return math.Abs(*a-*b) < 1e-9
	}

	for i, g := range cells {
		w := expected.Cells[i]
		if g.BlockID != w.BlockID || g.CellID != w.CellID || !equal(g.Throughput, w.Throughput) ||
			!equal(g.Latency, w.Latency) ||
			!equal(g.CPUUsage, w.CPUUsage) ||
			!equal(g.ThrottledRatio, w.ThrottledRatio) ||
			!equal(g.ThrottledTime, w.ThrottledTime) ||
			!equal(g.PSISome, w.PSISome) ||
			!equal(g.PSIFull, w.PSIFull) ||
			!equal(g.QuotaUtilization, w.QuotaUtilization) {
			t.Fatalf("summary mismatch for %s: %+v vs %+v", g.CellID, g, w)
		}
	}

	var golden struct {
		Contrasts []Contrast `json:"contrasts"`
	}
	if e = json.Unmarshal(b, &golden); e != nil {
		t.Fatal(e)
	}

	contrasts, e := Analyze(cells)
	if e != nil {
		t.Fatal(e)
	}

	if len(contrasts) != len(golden.Contrasts) {
		t.Fatalf("contrasts %d vs %d", len(contrasts), len(golden.Contrasts))
	}

	for i, g := range contrasts {
		w := golden.Contrasts[i]
		if g.Family != w.Family || g.Workload != w.Workload || g.Metric != w.Metric || g.Decision != w.Decision ||
			!reflect.DeepEqual(g.PairedBlocks, w.PairedBlocks) ||
			!reflect.DeepEqual(g.MissingBlocks, w.MissingBlocks) ||
			!equal(g.Estimate, w.Estimate) ||
			!equal(g.CILow, w.CILow) ||
			!equal(g.CIHigh, w.CIHigh) ||
			!equal(g.PValue, w.PValue) ||
			!equal(g.HolmThreshold, w.HolmThreshold) ||
			!reflect.DeepEqual(g.HolmRejected, w.HolmRejected) {
			t.Fatalf("contrast %d: %+v vs %+v", i, g, w)
		}
	}

	for _, c := range cells {
		if !c.Synthetic || len(c.Metrics) == 0 || len(c.CgroupDeltas) == 0 {
			t.Fatalf("incomplete: %+v", c)
		}
	}
}

func TestPilotSampleSizeFixture(t *testing.T) {
	dir := "../../../../testdata/migration/reference/synthetic/cpu-limits/pilot"
	readers := make([]*os.File, 0, 3)

	for _, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
		f, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}

		t.Cleanup(func() { _ = f.Close() })

		readers = append(readers, f)
	}

	cells, e := JoinPhase(readers[0], readers[1], readers[2], modePilot)
	if e != nil {
		t.Fatal(e)
	}

	got, e := SampleSizes(cells)
	if e != nil {
		t.Fatal(e)
	}

	b, e := os.ReadFile("../../../../testdata/migration/reference/synthetic/cpu-limits/sample-size.json")
	if e != nil {
		t.Fatal(e)
	}

	var want SizingResult
	if e = json.Unmarshal(b, &want); e != nil {
		t.Fatal(e)
	}

	if got.Status != want.Status || len(got.Scenarios) != len(want.Scenarios) {
		t.Fatalf("status %s/%s scenarios %d/%d", got.Status, want.Status, len(got.Scenarios), len(want.Scenarios))
	}

	for i, g := range got.Scenarios {
		w := want.Scenarios[i]
		if g.Family != w.Family || g.Workload != w.Workload || g.Status != w.Status || g.Underpowered != w.Underpowered ||
			!reflect.DeepEqual(g.RequiredBlocks, w.RequiredBlocks) ||
			!reflect.DeepEqual(g.ConfirmatoryBlocks, w.ConfirmatoryBlocks) ||
			!reflect.DeepEqual(g.PairedBlocks, w.PairedBlocks) ||
			!reflect.DeepEqual(g.MissingBlocks, w.MissingBlocks) {
			t.Fatalf("scenario %d: %+v vs %+v", i, g, w)
		}

		if g.SDUpper != nil && (w.SDUpper == nil || math.Abs(*g.SDUpper-*w.SDUpper) > 1e-9) {
			t.Fatalf("sd mismatch %d", i)
		}
	}
}

func TestS07PhaseUnknownCellAndMissingPair(t *testing.T) {
	dir := "../../../../testdata/migration/reference/synthetic/cpu-limits/confirmatory"
	readers := make([]*os.File, 0, 3)

	for _, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
		f, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}

		t.Cleanup(func() { _ = f.Close() })

		readers = append(readers, f)
	}

	cells, e := Join(readers[0], readers[1], readers[2])
	if e != nil {
		t.Fatal(e)
	}

	if _, e = SampleSizes(cells); e == nil {
		t.Fatal("confirmatory phase accepted as pilot")
	}

	corrupt := append([]Cell(nil), cells...)

	corrupt[0].Policy = "unknown"
	if _, e = Analyze(corrupt); e == nil {
		t.Fatal("unknown policy accepted")
	}

	var reduced []Cell

	for _, c := range cells {
		if c.BlockID == "synthetic-01" && c.CellID == "solo-cpu-bound-burstable-low" {
			continue
		}

		reduced = append(reduced, c)
	}

	contrasts, e := Analyze(reduced)
	if e != nil {
		t.Fatal(e)
	}

	found := false

	for _, c := range contrasts {
		if c.Family == "limit_effect" && c.Workload == "cpu-bound" {
			found = true

			if c.Decision != "incomplete" || len(c.MissingBlocks) != 1 {
				t.Fatalf("missing pair mishandled: %+v", c)
			}
		}
	}

	if !found {
		t.Fatal("contrast missing")
	}
}

func compareJSON(t *testing.T, path string, got, want any) {
	t.Helper()

	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s keys differ: %v / %v", path, got, w)
		}

		for k, v := range w {
			compareJSON(t, path+"/"+k, g[k], v)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s array differs", path)
		}

		for i := range w {
			compareJSON(t, fmt.Sprintf("%s/%d", path, i), g[i], w[i])
		}
	case float64:
		g, ok := got.(float64)
		if !ok || math.Abs(g-w) > 1e-9 {
			t.Fatalf("%s: %v != %v", path, got, w)
		}
	default:
		if !reflect.DeepEqual(got, w) {
			t.Fatalf("%s: %v != %v", path, got, w)
		}
	}
}

func TestSyntheticCompatibilityExports(t *testing.T) {
	base := "../../../../testdata/migration/reference/synthetic/cpu-limits"

	for _, phase := range []string{modePilot, phaseConfirmatory} {
		t.Run(phase, func(t *testing.T) {
			fs := make([]*os.File, 0, 3)

			for _, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
				f, e := os.Open(filepath.Join(base, phase, name))
				if e != nil {
					t.Fatal(e)
				}

				t.Cleanup(func() { _ = f.Close() })

				fs = append(fs, f)
			}

			cells, e := JoinPhase(fs[0], fs[1], fs[2], phase)
			if e != nil {
				t.Fatal(e)
			}

			var actual map[string]any

			file := "sample-size.json"

			if phase == modePilot {
				s, e := SampleSizes(cells)
				if e != nil {
					t.Fatal(e)
				}

				actual = ExportSizing(s)
			} else {
				cs, e := Analyze(cells)
				if e != nil {
					t.Fatal(e)
				}

				actual = ExportSummary(cells, cs)
				file = "analysis/summary.json"
			}

			raw, e := os.ReadFile(filepath.Join(base, file))
			if e != nil {
				t.Fatal(e)
			}

			var expected any
			if e = json.Unmarshal(raw, &expected); e != nil {
				t.Fatal(e)
			}

			b, e := json.Marshal(actual)
			if e != nil {
				t.Fatal(e)
			}

			var normalized any
			if e = json.Unmarshal(b, &normalized); e != nil {
				t.Fatal(e)
			}

			compareJSON(t, "$", normalized, expected)
		})
	}
}

func TestCSVCompatibilityExport(t *testing.T) {
	base := "../../../../testdata/migration/reference/synthetic/cpu-limits"
	files := make([]*os.File, 0, 3)

	for _, name := range []string{blocksFile, valueMetricsCsv, valueCgroupsCsv} {
		f, e := os.Open(filepath.Join(base, phaseConfirmatory, name))
		if e != nil {
			t.Fatal(e)
		}

		t.Cleanup(func() { _ = f.Close() })

		files = append(files, f)
	}

	cells, e := Join(files[0], files[1], files[2])
	if e != nil {
		t.Fatal(e)
	}

	var output bytes.Buffer
	if e = WriteSummaryCSV(&output, cells); e != nil {
		t.Fatal(e)
	}

	got, e := csv.NewReader(&output).ReadAll()
	if e != nil {
		t.Fatal(e)
	}

	source, e := os.Open(filepath.Join(base, "analysis", "summary.csv"))
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})

	want, e := csv.NewReader(source).ReadAll()
	if e != nil {
		t.Fatal(e)
	}

	if len(got) != len(want) || !reflect.DeepEqual(got[0], want[0]) {
		t.Fatal("CSV dimensions differ")
	}

	for i := 1; i < len(got); i++ {
		for j, w := range want[i] {
			g := got[i][j]
			if j == 13 {
				var a, b any
				if json.Unmarshal([]byte(g), &a) != nil || json.Unmarshal([]byte(w), &b) != nil || !reflect.DeepEqual(a, b) {
					t.Fatalf("parameters differ row %d", i)
				}

				continue
			}

			if j >= 5 && j <= 12 && w != "" {
				x, e1 := strconv.ParseFloat(g, 64)

				y, e2 := strconv.ParseFloat(w, 64)
				if e1 != nil || e2 != nil || math.Abs(x-y) > 1e-9 {
					t.Fatalf("value differs row %d column %d", i, j)
				}

				continue
			}

			if g != w {
				t.Fatalf("row %d column %d differs %q %q", i, j, g, w)
			}
		}
	}
}
