package analysis

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

func TestDeltaMediansPairedBootstrapAndStealContrast(t *testing.T) {
	rows := []DeltaRow{}

	for _, block := range []string{"b1", "b2", "b3"} {
		for rep := 1; rep <= 3; rep++ {
			rows = append(
				rows,
				DeltaRow{
					Block:      block,
					Arm:        "stock",
					Scenario:   workloadWakeup,
					Group:      valueProbe,
					Repetition: rep,
					Metrics:    map[string]float64{fieldLatency: 100},
				},
				DeltaRow{
					Block:      block,
					Arm:        "custom",
					Scenario:   workloadWakeup,
					Group:      valueProbe,
					Repetition: rep,
					Metrics:    map[string]float64{fieldLatency: 80},
				},
			)
		}
	}

	spec := DeltaSpec{
		Scenario:  workloadWakeup,
		Group:     valueProbe,
		Metric:    fieldLatency,
		Contrast:  kernelLabel,
		Direction: "lower",
		Expected:  "improve",
	}

	r, e := AnalyzeDelta(rows, spec, 20261024)
	if e != nil {
		t.Fatal(e)
	}

	if len(r.Pairs) != 3 || r.Decision != "improved" || r.Status != "PASS" || r.Ratio == nil ||
		math.Abs(*r.Ratio-.8) > 1e-12 ||
		r.OrientedRatio == nil ||
		math.Abs(*r.OrientedRatio-1.25) > 1e-12 ||
		r.AttributionVerified {
		t.Fatalf("%+v", r)
	}

	if _, e = AnalyzeDelta(rows, DeltaSpec{Scenario: "steal", Group: valueProbe, Metric: fieldLatency, Contrast: kernelLabel, Direction: "lower", Expected: "improve"}, 1); e == nil {
		t.Fatal("wrong steal contrast accepted")
	}

	rows = append(rows, rows[0])
	if _, e = AnalyzeDelta(rows, spec, 1); e == nil {
		t.Fatal("duplicate repetition accepted")
	}
}

func TestDeltaHistoricalReference(t *testing.T) {
	raw, err := os.ReadFile("testdata/delta-reference.json")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Rows []struct {
			Block, Arm, Scenario, Group string
			Rep                         int     `json:"rep"`
			P99                         float64 `json:"p99_us"`
		} `json:"rows"`
		Spec     DeltaSpec `json:"spec"`
		Expected struct {
			Ratio            float64 `json:"ratio"`
			Oriented         float64 `json:"oriented_ratio"`
			Low              float64 `json:"ci_low"`
			High             float64 `json:"ci_high"`
			Decision, Status string
		} `json:"expected"`
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}

	rows := make([]DeltaRow, 0, len(f.Rows))
	for _, r := range f.Rows {
		rows = append(
			rows,
			DeltaRow{
				Block:      r.Block,
				Arm:        r.Arm,
				Scenario:   r.Scenario,
				Group:      r.Group,
				Repetition: r.Rep,
				Metrics:    map[string]float64{"p99_us": r.P99},
			},
		)
	}

	got, err := AnalyzeDelta(rows, f.Spec, 20261024)
	if err != nil {
		t.Fatal(err)
	}

	for _, pair := range []struct {
		got  *float64
		want float64
	}{{got.Ratio, f.Expected.Ratio}, {got.OrientedRatio, f.Expected.Oriented}, {got.CILow, f.Expected.Low}, {got.CIHigh, f.Expected.High}} {
		if pair.got == nil || math.Abs(*pair.got-pair.want) > 1e-12 {
			t.Fatalf("historical mismatch: %+v expected %+v", got, f.Expected)
		}
	}

	if got.Decision != f.Expected.Decision || got.Status != f.Expected.Status {
		t.Fatalf("historical verdict mismatch: %+v expected %+v", got, f.Expected)
	}
}

func TestDeltaBlockFloorAndEquivalenceBand(t *testing.T) {
	makeRows := func(values []float64) []DeltaRow {
		rows := make([]DeltaRow, 0, 2*len(values))
		for i, v := range values {
			block := string(rune('a' + i))
			rows = append(
				rows,
				DeltaRow{
					Block:      block,
					Arm:        "stock",
					Scenario:   modeQuota,
					Group:      modeLimited,
					Repetition: 1,
					Metrics:    map[string]float64{fieldCpu: 100},
				},
				DeltaRow{
					Block:      block,
					Arm:        "custom",
					Scenario:   modeQuota,
					Group:      modeLimited,
					Repetition: 1,
					Metrics:    map[string]float64{fieldCpu: v},
				},
			)
		}

		return rows
	}

	spec := DeltaSpec{
		Scenario:  modeQuota,
		Group:     modeLimited,
		Metric:    fieldCpu,
		Contrast:  kernelLabel,
		Direction: equivalentLabel,
		Expected:  equivalentLabel,
	}
	for _, tc := range []struct {
		values           []float64
		decision, status string
	}{{[]float64{100, 100}, statusInconclusive, "INCONCLUSIVE"}, {[]float64{100, 100, 100}, equivalentLabel, "PASS"}, {[]float64{110, 110, 110}, "different", "FAIL"}} {
		r, err := AnalyzeDeltaWithResamples(makeRows(tc.values), spec, 7, 500)
		if err != nil || r.Decision != tc.decision || r.Status != tc.status {
			t.Fatalf("result %+v, %v", r, err)
		}
	}

	if _, err := AnalyzeDeltaWithResamples(nil, spec, 7, 0); err == nil {
		t.Fatal("zero resamples accepted")
	}
}
