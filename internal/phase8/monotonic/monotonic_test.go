package monotonic

import (
	"math"
	"reflect"
	"testing"
)

func TestFitMonotonicAndBounds(t *testing.T) {
	fit, err := FitMonotonic([]Observation{{100, 120}, {200, 100}, {300, 90}, {400, 80}}, "lower", .95)
	if err != nil {
		t.Fatal(err)
	}

	if fit.XMin != 100 || fit.XMax != 400 || !reflect.DeepEqual(fit.Values, []float64{120, 100, 90, 80}) {
		t.Fatalf("unexpected fit: %+v", fit)
	}

	for i, v := range fit.Values {
		if fit.Lower[i] > v || fit.Upper[i] < v {
			t.Fatalf("invalid bounds: %+v", fit)
		}
	}

	got, err := fit.Predict(250)
	if err != nil || got != 95 {
		t.Fatalf("interpolation: %v, %v", got, err)
	}
}

func TestPoolAdjacentViolators(t *testing.T) {
	fit, err := FitMonotonic([]Observation{{100, 10}, {200, 15}, {300, 12}}, "lower", .95)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(fit.Values, []float64{12.5, 12.5, 12}) {
		t.Fatalf("values: %v", fit.Values)
	}
}

func TestUnusualConfidenceAndFiniteInterpolation(t *testing.T) {
	fit, err := FitMonotonic([]Observation{{1, 10}}, "higher", .8)
	if err != nil {
		t.Fatal(err)
	}

	want := 10 + math.Sqrt2*math.Erfinv(.8)*.5
	if math.Abs(fit.Upper[0]-want) > 1e-12 {
		t.Fatalf("upper=%v, want %v", fit.Upper[0], want)
	}

	bad := Fit{XMin: 0, XMax: 1, Xs: []float64{0, 1}, Values: []float64{1, math.Inf(1)}}
	if _, err = bad.Predict(.5); err == nil {
		t.Fatal("accepted nonfinite fit")
	}

	large := Fit{XMin: 0, XMax: 1, Xs: []float64{0, 1}, Values: []float64{-math.MaxFloat64, math.MaxFloat64}}

	value, err := large.Predict(.5)
	if err != nil || value != 0 {
		t.Fatalf("interpolation: %v %v", value, err)
	}
}

func TestRejectInvalidAndExtrapolation(t *testing.T) {
	for _, obs := range [][]Observation{nil, {{100, 1}, {100, 2}}, {{math.NaN(), 1}}, {{1, math.Inf(1)}}} {
		if _, err := FitMonotonic(obs, "lower", .95); err == nil {
			t.Fatalf("accepted %v", obs)
		}
	}

	if _, err := FitMonotonic([]Observation{{1, 1}}, "unknown", .95); err == nil {
		t.Fatal("accepted unknown direction")
	}

	if _, err := FitMonotonic([]Observation{{1, 1}}, "lower", .5); err == nil {
		t.Fatal("accepted confidence")
	}

	fit, err := FitMonotonic([]Observation{{100, 1}, {200, 2}}, "higher", .95)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := fit.Predict(99); err == nil {
		t.Fatal("accepted extrapolation")
	}
}

func TestResponseTableFiltersAndConfidence(t *testing.T) {
	var rows []Row

	for _, cell := range []struct {
		x      float64
		values []float64
	}{{100, []float64{198, 200, 202}}, {200, []float64{119, 120, 121}}, {300, []float64{99, 100, 101}}} {
		for _, v := range cell.values {
			x, value := cell.x, v
			rows = append(rows, Row{X: &x, Value: &value, Valid: true})
		}
	}

	x, value := 400.0, 90.0
	rows = append(
		rows,
		Row{X: &x, Value: &value},
		Row{X: &x, Value: &value, Valid: true, DependencyBound: "postgres"},
		Row{Valid: true},
	)

	fit, err := FitResponseTable(rows, "lower", 3, .95)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(fit.Xs, []float64{100, 200, 300}) || fit.SampleCount != 9 {
		t.Fatalf("unexpected fit: %+v", fit)
	}

	for i, v := range fit.Values {
		if !(fit.Lower[i] < v && v < fit.Upper[i]) {
			t.Fatalf("uncertainty absent: %+v", fit)
		}
	}

	if _, err := FitResponseTable(rows[:3], "lower", 3, .95); err == nil {
		t.Fatal("accepted a single level")
	}
}
