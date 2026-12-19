// Package sizing contains shared paired-pilot sample size calculations.
package sizing

import (
	"encoding/json"
	"fmt"
	"math"
)

// ParseCounts validates versioned sample-size records and returns frozen counts.
func ParseCounts(data []byte) (map[[2]string]int, error) {
	out := map[[2]string]int{}
	if len(data) == 0 {
		return out, nil
	}

	var rec struct {
		SchemaVersion int `json:"schema_version"`
		Scenarios     []struct {
			Scenario    string `json:"scenario"`
			Metric      string `json:"metric"`
			Count       *int   `json:"confirmatory_blocks"`
			Descriptive bool   `json:"descriptive"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}

	if rec.SchemaVersion != 1 || len(rec.Scenarios) == 0 {
		return nil, fmt.Errorf("invalid sample-size record")
	}

	seen := map[[2]string]bool{}

	for _, s := range rec.Scenarios {
		k := [2]string{s.Scenario, s.Metric}
		if invalidCountKey(seen, k) {
			return nil, fmt.Errorf("invalid frozen counts")
		}

		seen[k] = true

		if s.Count == nil {
			if !s.Descriptive {
				return nil, fmt.Errorf("missing frozen count")
			}

			continue
		}

		if *s.Count < 1 {
			return nil, fmt.Errorf("invalid frozen count")
		}

		out[k] = *s.Count
	}

	return out, nil
}

func invalidCountKey(seen map[[2]string]bool, k [2]string) bool {
	return k[0] == "" || k[1] == "" || seen[k]
}

func critical(p float64, df int) float64 {
	z := math.Sqrt2 * math.Erfinv(2*p-1)
	d := float64(df)
	z2 := z * z
	z3 := z2 * z
	z5 := z3 * z2
	z7 := z5 * z2

	return z + (z3+z)/(4*d) + (5*z5+16*z3+3*z)/(96*d*d) + (3*z7+19*z5+17*z3-15*z)/(384*d*d*d)
}

// StudentT approximates a Student-t quantile for the analysis degrees of freedom.
func StudentT(p float64, df int) (float64, error) {
	if !validProbability(p) || df < 2 {
		return 0, fmt.Errorf("invalid t quantile")
	}

	return critical(p, df), nil
}

// Required returns the first paired count meeting the t-based power estimate.
func Required(sd, effect, alpha, power float64) (int, error) {
	if invalidSizingInputs(sd, effect) || !validProbability(alpha) || !validProbability(power) {
		return 0, fmt.Errorf("invalid sizing parameters")
	}

	if sd == 0 {
		return 3, nil
	}

	delta := math.Log(1 + effect)
	for n := 3; n <= 100000; n++ {
		x := (critical(1-alpha/2, n-1) + critical(power, n-1)) * sd / delta
		if float64(n) >= x*x {
			return n, nil
		}
	}

	return 0, fmt.Errorf("required paired blocks exceed 100000")
}

func validProbability(p float64) bool { return p > 0 && p < 1 }

func invalidSizingInputs(sd, effect float64) bool {
	return math.IsNaN(sd) || math.IsInf(sd, 0) || sd < 0 || effect <= 0 || math.IsNaN(effect) || math.IsInf(effect, 0)
}

// Spread returns sample standard deviation and its Wilson-Hilferty 95% upper bound.
func Spread(logs []float64) (resultSD, resultUpper float64, resultErr error) {
	if len(logs) < 3 {
		return 0, 0, fmt.Errorf("at least three paired blocks required")
	}

	mean := 0.0

	for _, x := range logs {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, 0, fmt.Errorf("invalid log ratio")
		}

		mean += x
	}

	mean /= float64(len(logs))

	v := 0.0
	for _, x := range logs {
		v += (x - mean) * (x - mean)
	}

	sd := math.Sqrt(v / float64(len(logs)-1))
	df := float64(len(logs) - 1)
	z := -1.644853625133699

	chi := df * math.Pow(1-2/(9*df)+z*math.Sqrt(2/(9*df)), 3)
	if chi <= 0 {
		return 0, 0, fmt.Errorf("invalid variance bound")
	}

	return sd, sd * math.Sqrt(df/chi), nil
}
