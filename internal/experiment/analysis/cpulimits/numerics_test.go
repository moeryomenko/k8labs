package cpulimits

import (
	"math"
	"testing"
)

func TestPairedLogRatiosPreserveMissing(t *testing.T) {
	a, b, c := 100.0, 110.0, 200.0

	got, err := PairLogRatios(map[string]*float64{"b1": &a, "b2": &c}, map[string]*float64{"b1": &b, "b2": nil})
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Blocks) != 1 || got.Blocks[0] != "b1" || len(got.Missing) != 1 || got.Missing[0] != "b2" ||
		math.Abs(got.Logs[0]-math.Log(1.1)) > 1e-14 {
		t.Fatalf("%+v", got)
	}

	zero := 0.0
	if _, err = PairLogRatios(map[string]*float64{"b1": &a}, map[string]*float64{"b1": &zero}); err == nil {
		t.Fatal("zero accepted")
	}
}

func TestIntervalsMatchLegacyFixtures(t *testing.T) {
	logs := make([]float64, 0, 5)
	for _, v := range []float64{1.05, 1.10, 1.15, 1.20, 1.25} {
		logs = append(logs, math.Log(v))
	}

	interval, err := PairedTInterval(logs, .95)
	if err != nil {
		t.Fatal(err)
	}

	for i, pair := range [][2]float64{{interval.Estimate, 1.1478211337169046}, {interval.Low, 1.0536865091775616}, {interval.High, 1.2503655912188805}} {
		if math.Abs(pair[0]-pair[1]) > 1e-12 {
			t.Fatalf("t interval %d: %v", i, pair)
		}
	}

	logs = make([]float64, 0, 4)
	for _, v := range []float64{.8, .9, 1.1, 1.2} {
		logs = append(logs, math.Log(v))
	}

	first, err := BootstrapInterval(logs, 500, 91, .95)
	if err != nil {
		t.Fatal(err)
	}

	second, err := BootstrapInterval(logs, 500, 91, .95)
	if err != nil || first != second {
		t.Fatal("bootstrap is not deterministic")
	}

	for i, pair := range [][2]float64{{first.Estimate, .9873624504488285}, {first.Low, .848528137423857}, {first.High, 1.1489125293076057}} {
		if math.Abs(pair[0]-pair[1]) > 1e-12 {
			t.Fatalf("bootstrap %d: %v", i, pair)
		}
	}
}

func TestHolmPlannedFamilyAndInvalidInputs(t *testing.T) {
	d, err := Holm([]float64{.001, .018, .04}, 4, .05)
	if err != nil {
		t.Fatal(err)
	}

	if !d[0].Rejected || d[1].Rejected || d[2].Rejected || math.Abs(d[1].Threshold-1.0/60) > 1e-14 {
		t.Fatalf("%+v", d)
	}

	if _, err = Holm([]float64{math.NaN()}, 4, .05); err == nil {
		t.Fatal("NaN accepted")
	}

	if _, err = BootstrapInterval([]float64{0}, 100001, 1, .95); err == nil {
		t.Fatal("unbounded bootstrap accepted")
	}

	if _, err = PairedTInterval([]float64{0, math.Inf(1)}, .95); err == nil {
		t.Fatal("infinite log accepted")
	}
}
