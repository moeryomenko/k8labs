package analysis

import (
	"math"
	"testing"
)

func TestPairAndFrozenBootstrap(t *testing.T) {
	p, e := Pair(
		[]Observation{{"b2", controlLabel, 100}, {"b1", controlLabel, 100}, {"b1", fieldArm, 80}, {"b2", fieldArm, 80}},
		controlLabel,
		fieldArm,
		true,
	)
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

	if _, e = Pair([]Observation{{"b1", controlLabel, 0}, {"b1", fieldArm, 1}}, controlLabel, fieldArm, true); e == nil {
		t.Fatal("zero accepted")
	}

	if _, e = Pair([]Observation{{"b1", controlLabel, 1}}, controlLabel, fieldArm, true); e == nil {
		t.Fatal("missing pair accepted")
	}
}
