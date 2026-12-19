package cpulimits

import (
	"errors"
	"math"
	"sort"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
)

// PairedLogResult preserves both complete and missing block identities.
type PairedLogResult struct {
	Blocks, Missing []string
	Logs            []float64
}

// PairLogRatios computes treatment/control log ratios without filling gaps.
func PairLogRatios(control, treatment map[string]*float64) (PairedLogResult, error) {
	result := PairedLogResult{Blocks: []string{}, Missing: []string{}, Logs: []float64{}}
	names := map[string]bool{}

	for _, arm := range []map[string]*float64{control, treatment} {
		for k, v := range arm {
			if k == "" {
				return PairedLogResult{}, errors.New("empty block identity")
			}

			if invalidPositiveRatio(v) {
				return PairedLogResult{}, errors.New("measurement must be positive and finite")
			}

			names[k] = true
		}
	}

	ordered := make([]string, 0, len(names))
	for k := range names {
		ordered = append(ordered, k)
	}

	sort.Strings(ordered)

	for _, k := range ordered {
		a, b := control[k], treatment[k]
		if a == nil || b == nil {
			result.Missing = append(result.Missing, k)
			continue
		}

		result.Blocks = append(result.Blocks, k)
		result.Logs = append(result.Logs, math.Log(*b)-math.Log(*a))
	}

	return result, nil
}

func invalidPositiveRatio(v *float64) bool {
	return v != nil && (*v <= 0 || math.IsNaN(*v) || math.IsInf(*v, 0))
}

func finiteMean(values []float64) (float64, error) {
	if len(values) == 0 {
		return 0, errors.New("missing values")
	}

	sum := 0.0

	for i, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, errors.New("nonfinite value")
		}

		sum += (v - sum) / float64(i+1)
		if math.IsNaN(sum) || math.IsInf(sum, 0) {
			return 0, errors.New("mean overflow")
		}
	}

	return sum, nil
}

func expFinite(v float64) (float64, error) {
	n := math.Exp(v)
	if n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, errors.New("ratio overflow or underflow")
	}

	return n, nil
}

// GeometricMean computes the geometric mean of positive finite values.
func GeometricMean(values []float64) (float64, error) {
	logs := make([]float64, len(values))
	for i, v := range values {
		if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, errors.New("value must be positive and finite")
		}

		logs[i] = math.Log(v)
	}

	return GeometricMeanLogs(logs)
}

// GeometricMeanLogs computes a ratio from finite log ratios.
func GeometricMeanLogs(logs []float64) (float64, error) {
	m, e := finiteMean(logs)
	if e != nil {
		return 0, e
	}

	return expFinite(m)
}

type RatioInterval struct {
	Estimate, Low, High float64
	N                   int
}

// PairedTInterval reports a two-sided paired-t interval on the ratio scale.
func PairedTInterval(logs []float64, confidence float64) (RatioInterval, error) {
	var zero RatioInterval
	if invalidTIntervalInputs(logs, confidence) {
		return zero, errors.New("invalid sample count or confidence")
	}

	m, e := finiteMean(logs)
	if e != nil {
		return zero, e
	}

	sum := 0.0

	for _, v := range logs {
		d := v - m

		sum += d * d
		if math.IsInf(sum, 0) {
			return zero, errors.New("variance overflow")
		}
	}

	prob := .5 + confidence/2
	if prob >= 1 {
		return zero, errors.New("confidence exceeds numerical precision")
	}

	half := studentQuantile(prob, len(logs)-1) * math.Sqrt(sum/float64(len(logs)-1)) / math.Sqrt(float64(len(logs)))

	estimate, e := expFinite(m)
	if e != nil {
		return zero, e
	}

	low, e := expFinite(m - half)
	if e != nil {
		return zero, e
	}

	high, e := expFinite(m + half)
	if e != nil {
		return zero, e
	}

	return RatioInterval{estimate, low, high, len(logs)}, nil
}

func invalidTIntervalInputs(logs []float64, confidence float64) bool {
	return len(logs) < 2 || confidence <= 0 || confidence >= 1 || math.IsNaN(confidence)
}

// BootstrapInterval resamples complete paired blocks using CPython-compatible
// seeded draws. Work is bounded; the result does not qualify its input data.
func BootstrapInterval(logs []float64, resamples int, seed int64, confidence float64) (RatioInterval, error) {
	var zero RatioInterval
	if invalidBootstrapInputs(logs, resamples, confidence) {
		return zero, errors.New("invalid bootstrap size or confidence")
	}

	mean, e := finiteMean(logs)
	if e != nil {
		return zero, e
	}

	magnitude := legacyrand.SeedMagnitude(seed)
	rng := legacyrand.New(magnitude)

	means := make([]float64, resamples)
	for i := range means {
		m := 0.0

		for j := range logs {
			v := logs[rng.Below(len(logs))]
			m += (v - m) / float64(j+1)
		}

		if math.IsNaN(m) || math.IsInf(m, 0) {
			return zero, errors.New("bootstrap mean overflow")
		}

		means[i] = m
	}

	sort.Float64s(means)

	tail := (1 - confidence) / 2
	lowIndex := int(math.Floor(tail * float64(resamples-1)))
	highIndex := int(math.Floor((1 - tail) * float64(resamples-1)))

	estimate, e := expFinite(mean)
	if e != nil {
		return zero, e
	}

	low, e := expFinite(means[lowIndex])
	if e != nil {
		return zero, e
	}

	high, e := expFinite(means[highIndex])
	if e != nil {
		return zero, e
	}

	return RatioInterval{estimate, low, high, len(logs)}, nil
}

func invalidBootstrapInputs(logs []float64, resamples int, confidence float64) bool {
	return len(logs) == 0 || resamples < 1 || resamples > 100000 || len(logs) > 10000000/resamples || confidence <= 0 ||
		confidence >= 1 ||
		math.IsNaN(confidence)
}

type HolmDecision struct {
	PValue, Threshold float64
	Rejected          bool
}

// Holm applies step-down correction using the full predeclared family size.
func Holm(pvalues []float64, planned int, alpha float64) ([]HolmDecision, error) {
	if planned < 1 || planned < len(pvalues) || alpha <= 0 || alpha >= 1 || math.IsNaN(alpha) {
		return nil, errors.New("invalid family size or alpha")
	}

	indices := make([]int, len(pvalues))
	for i, p := range pvalues {
		if invalidPValue(p) {
			return nil, errors.New("invalid p-value")
		}

		indices[i] = i
	}

	sort.SliceStable(indices, func(i, j int) bool { return pvalues[indices[i]] < pvalues[indices[j]] })

	out := make([]HolmDecision, len(pvalues))
	stopped := false

	for rank, index := range indices {
		threshold := alpha / float64(planned-rank)
		rejected := !stopped && pvalues[index] <= threshold
		stopped = !rejected
		out[index] = HolmDecision{pvalues[index], threshold, rejected}
	}

	return out, nil
}

func invalidPValue(p float64) bool {
	return p < 0 || p > 1 || math.IsNaN(p) || math.IsInf(p, 0)
}
