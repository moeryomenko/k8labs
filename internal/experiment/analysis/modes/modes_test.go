package modes

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPairedByRepetitionAndMissingRows(t *testing.T) {
	meta := Meta{CPUs: 2, Reps: 2, Modes: []string{"smp", modeConcur}, Scenarios: []string{"weighted_threads"}}

	var rows []Row

	values := map[string][][]int64{"smp": {{60, 30, 10}, {40, 40, 20}}, modeConcur: {{40, 40, 20}, {20, 40, 40}}}

	for _, mode := range meta.Modes {
		for rep := 1; rep <= 2; rep++ {
			for i, u := range []unit{{"w400-t1", 400, 1, fieldGroup}, {"w200-t2", 200, 2, fieldGroup}, {"w100-t4", 100, 4, fieldGroup}} {
				rows = append(
					rows,
					Row{
						Scenario: "weighted_threads",
						Mode:     mode,
						Group:    u.name,
						Kind:     u.kind,
						Weight:   u.weight,
						Threads:  u.threads,
						CPUs:     2,
						Rep:      rep,
						Usage:    values[mode][rep-1][i],
						Elapsed:  10,
					},
				)
			}
		}
	}

	meta.Rows = len(rows)

	result, err := Analyze(rows, meta)
	if err != nil {
		t.Fatal(err)
	}

	var ratio *float64

	for _, share := range result.Shares {
		if share.Mode == modeConcur && share.Group == "w400-t1" {
			ratio = share.RelativeToSMP
		}
	}

	if ratio == nil || math.Abs(*ratio-0.5833) > 1e-9 {
		t.Fatalf("paired ratio %v", ratio)
	}

	bad := append([]Row(nil), rows...)

	bad[len(bad)-1] = bad[0]
	if _, err = Analyze(bad, meta); err == nil {
		t.Fatal("duplicate/missing row accepted")
	}
}

func TestLegacyOracle(t *testing.T) {
	// Frozen from the historical reference implementation before its retirement.
	out, err := os.ReadFile("testdata/legacy-oracle.json")
	if err != nil {
		t.Fatal(err)
	}

	var input struct {
		Rows    []Row            `json:"rows"`
		Meta    Meta             `json:"meta"`
		Wide    []map[string]any `json:"wide"`
		Pods    []map[string]any `json:"pods"`
		Metrics []map[string]any `json:"metrics"`
	}
	if err = json.Unmarshal(out, &input); err != nil {
		t.Fatal(err)
	}

	got, err := Analyze(input.Rows, input.Meta)
	if err != nil {
		t.Fatal(err)
	}

	compareRows(t, got.Shares, input.Wide)
	compareRows(t, got.Pods, input.Pods)
	compareRows(t, got.Metrics, input.Metrics)
	t.Logf("legacy parity: %d shares, %d pod rows, %d metric rows", len(got.Shares), len(got.Pods), len(got.Metrics))
}

func compareRows(t *testing.T, actual any, want []map[string]any) {
	t.Helper()

	raw, e := json.Marshal(actual)
	if e != nil {
		t.Fatal(e)
	}

	var maps []map[string]any
	if e = json.Unmarshal(raw, &maps); e != nil {
		t.Fatal(e)
	}

	if len(maps) != len(want) {
		t.Fatalf("row counts %d != %d", len(maps), len(want))
	}

	for i := range want {
		for k, v := range maps[i] {
			w, ok := want[i][k]
			if !ok {
				t.Fatalf("row %d extra field %s", i, k)
			}

			if v == nil && w == "" {
				continue
			}

			if x, ok := v.(float64); ok {
				y, ok := w.(float64)
				if !ok || math.Abs(x-y) > 1e-8 {
					t.Fatalf("row %d %s: %v != %v", i, k, v, w)
				}

				continue
			}

			if v != w {
				t.Fatalf("row %d %s: %v != %v", i, k, v, w)
			}
		}
	}
}

func TestIsolatedSmokeOracle(t *testing.T) {
	dir := os.Getenv("K8LABS_MODES_SMOKE_ORACLE")
	if dir == "" {
		t.Skip("optional isolated smoke oracle")
	}

	read := func(name string) []byte {
		t.Helper()

		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		return b
	}
	matrix, meta := read("smoke.matrix.jsonl"), read("smoke.meta.json")

	got, err := AnalyzeSmoke(matrix, meta)
	if err != nil {
		t.Fatal(err)
	}

	if got.Synthetic || got.CampaignEligible || got.Scope != "disposable-kvm-guest-smoke (self-reported)" {
		t.Fatal("incorrect smoke classification")
	}

	var expected struct {
		Shares  []map[string]any `json:"shares"`
		Pods    []map[string]any `json:"pods"`
		Metrics []map[string]any `json:"metrics"`
	}
	if err = json.Unmarshal(read("smoke.legacy.json"), &expected); err != nil {
		t.Fatal(err)
	}

	compareRows(t, got.Shares, expected.Shares)
	compareRows(t, got.Pods, expected.Pods)
	compareRows(t, got.Metrics, expected.Metrics)
	t.Logf("isolated smoke parity: %d shares, %d pod rows, %d metrics", len(got.Shares), len(got.Pods), len(got.Metrics))

	var metadata map[string]any
	if err = json.Unmarshal(meta, &metadata); err != nil {
		t.Fatal(err)
	}

	metadata["boot_id"] = "other"

	bad, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = AnalyzeSmoke(matrix, bad); err == nil {
		t.Fatal("mismatched smoke boot accepted")
	}

	lines := strings.Split(strings.TrimSpace(string(matrix)), "\n")

	var first map[string]any
	if err = json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}

	first["cell_id"] = "b001-p20"

	altered, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}

	lines[0] = string(altered)
	if _, err = AnalyzeSmoke([]byte(strings.Join(lines, "\n")+"\n"), meta); err == nil {
		t.Fatal("swapped cell ID accepted")
	}
}
