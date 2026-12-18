package analysis

import (
	"math"
	"testing"
)

func TestPairAndFrozenBootstrap(t *testing.T) {
	p, e := Pair([]Observation{{"b2", "control", 100}, {"b1", "control", 100}, {"b1", "arm", 80}, {"b2", "arm", 80}}, "control", "arm", true)
	if e != nil {
		t.Fatal(e)
	}
	if p.Blocks[0] != "b1" || math.Abs(p.GeometricMean-1.25) > 1e-12 {
		t.Fatalf("%+v", p)
	}
	b, e := Bootstrap(p.LogRatios, [][]int{{0, 1}, {1, 1}})
	if e != nil || math.Abs(b[0]-1.25) > 1e-12 {
		t.Fatal(b, e)
	}
	if _, e = Pair([]Observation{{"b1", "control", 0}, {"b1", "arm", 1}}, "control", "arm", true); e == nil {
		t.Fatal("zero accepted")
	}
	if _, e = Pair([]Observation{{"b1", "control", 1}}, "control", "arm", true); e == nil {
		t.Fatal("missing pair accepted")
	}
}
