// Package monotonic computes bounded statistics for explicit measured inputs.
// It neither invokes nor implements an external autosizer service.
package monotonic

import (
	"errors"
	"math"
	"sort"
)

type (
	Observation struct{ X, Value float64 }
	Fit         struct {
		Direction                string
		XMin, XMax               float64
		Xs, Values, Lower, Upper []float64
		SampleCount              int
	}
)

type Row struct {
	X, Value        *float64
	Valid           bool
	DependencyBound string
}

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }
func zScore(confidence float64) float64 {
	switch confidence {
	case 0.90:
		return 1.645
	case 0.99:
		return 2.576
	default:
		return math.Sqrt2 * math.Erfinv(confidence)
	}
}

// Predict interpolates only within the observed range.
func (fit Fit) Predict(x float64) (float64, error) {
	if !finite(x) || len(fit.Xs) == 0 || len(fit.Xs) != len(fit.Values) || x < fit.XMin || x > fit.XMax {
		return 0, errors.New("x is outside measured range")
	}

	return interpolate(fit, x)
}

func interpolate(fit Fit, x float64) (float64, error) {
	for i, point := range fit.Xs {
		if !finite(point) || !finite(fit.Values[i]) {
			return 0, errors.New("invalid fit coordinates")
		}

		if x == point {
			return fit.Values[i], nil
		}

		if i > 0 && x < point {
			left := fit.Xs[i-1]
			if point <= left {
				return 0, errors.New("invalid fit coordinates")
			}

			fraction := (x - left) / (point - left)

			result := (1-fraction)*fit.Values[i-1] + fraction*fit.Values[i]
			if !finite(result) {
				return 0, errors.New("interpolation overflow")
			}

			return result, nil
		}
	}

	return 0, errors.New("bounded interpolation failed")
}

type block struct {
	sum   float64
	count int
}

func pav(values []float64, decreasing bool) ([]float64, error) {
	blocks := make([]block, 0, len(values))
	for _, value := range values {
		if decreasing {
			value = -value
		}

		blocks = append(blocks, block{sum: value, count: 1})
		for len(blocks) > 1 {
			n := len(blocks)

			left, right := blocks[n-2], blocks[n-1]
			if left.sum/float64(left.count) <= right.sum/float64(right.count) {
				break
			}

			blocks[n-2] = block{sum: left.sum + right.sum, count: left.count + right.count}

			blocks = blocks[:n-1]
			if !finite(blocks[n-2].sum) {
				return nil, errors.New("numeric overflow")
			}
		}
	}

	result := make([]float64, 0, len(values))

	for _, b := range blocks {
		value := b.sum / float64(b.count)
		if decreasing {
			value = -value
		}

		for i := 0; i < b.count; i++ {
			result = append(result, value)
		}
	}

	return result, nil
}

// FitMonotonic computes a monotonic curve and residual confidence bounds.
func FitMonotonic(observations []Observation, direction string, confidence float64) (Fit, error) {
	if err := validateFitInput(observations, direction, confidence); err != nil {
		return Fit{}, err
	}

	ordered := append([]Observation(nil), observations...)
	for _, v := range ordered {
		if !finite(v.X) || !finite(v.Value) {
			return Fit{}, errors.New("observations must be finite")
		}
	}

	sort.Slice(ordered, func(i, j int) bool { return ordered[i].X < ordered[j].X })
	raw := make([]float64, len(ordered))

	xs := make([]float64, len(ordered))
	for i, v := range ordered {
		if i > 0 && v.X <= ordered[i-1].X {
			return Fit{}, errors.New("x values must be strictly increasing")
		}

		xs[i] = v.X
		raw[i] = v.Value
	}

	return buildMonotonicFit(direction, confidence, raw, xs)
}

func buildMonotonicFit(direction string, confidence float64, raw, xs []float64) (Fit, error) {
	values, err := pav(raw, direction == "lower")
	if err != nil {
		return Fit{}, err
	}

	var spread float64
	if len(raw) == 1 {
		spread = math.Abs(raw[0]) * 0.05
	} else {
		var mean float64
		for i := range raw {
			mean += (raw[i] - values[i]) / float64(len(raw))
		}

		for i := range raw {
			delta := raw[i] - values[i] - mean
			spread += delta * delta / float64(len(raw))
		}

		spread = math.Sqrt(spread)
	}

	if !finite(spread) {
		return Fit{}, errors.New("numeric overflow")
	}

	margin := zScore(confidence) * spread

	lower, upper := make([]float64, len(raw)), make([]float64, len(raw))
	for i, value := range values {
		lower[i] = math.Max(0, value-margin)

		upper[i] = value + margin
		if !finite(lower[i]) || !finite(upper[i]) {
			return Fit{}, errors.New("numeric overflow")
		}
	}

	return Fit{
		Direction: direction,
		XMin:      xs[0],
		XMax:      xs[len(xs)-1],
		Xs:        xs,
		Values:    values,
		Lower:     lower,
		Upper:     upper,
	}, nil
}

func validateFitInput(observations []Observation, direction string, confidence float64) error {
	if direction != "lower" && direction != "higher" {
		return errors.New("direction must be lower or higher")
	}

	if len(observations) == 0 || len(observations) > 1_000_000 {
		return errors.New("invalid observation count")
	}

	if !finite(confidence) || confidence <= 0.5 || confidence >= 1 {
		return errors.New("confidence must be between 0.5 and 1")
	}

	return nil
}

// FitResponseTable excludes invalid and dependency-bound rows and requires repeated observations at two levels.
func FitResponseTable(rows []Row, direction string, minSamples int, confidence float64) (Fit, error) {
	if minSamples < 2 || len(rows) > 1_000_000 {
		return Fit{}, errors.New("invalid minimum or row count")
	}

	grouped := map[float64][]float64{}
	groupResponseObservations(rows, grouped)

	var observations []Observation

	for x, values := range grouped {
		if len(values) < minSamples {
			continue
		}

		var mean float64
		for _, value := range values {
			mean += value / float64(len(values))
		}

		if !finite(mean) {
			return Fit{}, errors.New("numeric overflow")
		}

		observations = append(observations, Observation{X: x, Value: mean})
	}

	if len(observations) < 2 {
		return Fit{}, errors.New("insufficient usable measured cells")
	}

	fit, err := FitMonotonic(observations, direction, confidence)
	if err != nil {
		return Fit{}, err
	}

	return fitGroupedResponse(confidence, grouped, fit)
}

func fitGroupedResponse(confidence float64, grouped map[float64][]float64, fit Fit) (Fit, error) {
	for i, x := range fit.Xs {
		samples := grouped[x]

		var mean float64
		for _, v := range samples {
			mean += v / float64(len(samples))
		}

		var variance float64

		for _, v := range samples {
			d := v - mean
			variance += d * d / float64(len(samples)-1)
		}

		margin := zScore(confidence) * math.Sqrt(variance) / math.Sqrt(float64(len(samples)))
		if !finite(margin) {
			return Fit{}, errors.New("numeric overflow")
		}

		fit.Lower[i] = math.Max(0, math.Min(fit.Lower[i], fit.Values[i]-margin))
		fit.Upper[i] = math.Max(fit.Upper[i], fit.Values[i]+margin)
		fit.SampleCount += len(samples)
	}

	return fit, nil
}

func groupResponseObservations(rows []Row, grouped map[float64][]float64) {
	for _, row := range rows {
		if !row.Valid || (row.DependencyBound != "" && row.DependencyBound != "no") || row.X == nil || row.Value == nil ||
			!finite(*row.X) ||
			!finite(*row.Value) {
			continue
		}

		grouped[*row.X] = append(grouped[*row.X], *row.Value)
	}
}
