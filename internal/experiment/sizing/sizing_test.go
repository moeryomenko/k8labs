package sizing

import (
	"math"
	"testing"
)

func TestProbabilityBounds(t *testing.T) {
	for _, p := range []float64{math.NaN(), math.Inf(-1), math.Inf(1), 0, 1} {
		if _, err := Required(1, .1, p, .9); err == nil {
			t.Errorf("alpha %v accepted", p)
		}

		if _, err := Required(1, .1, .05, p); err == nil {
			t.Errorf("power %v accepted", p)
		}

		if _, err := StudentT(p, 3); err == nil {
			t.Errorf("quantile %v accepted", p)
		}
	}
}
