// Package analysis contains pure paired-block statistics.
package analysis

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

type Observation struct {
	Block string
	Arm   string
	Value float64
}
type Paired struct {
	Blocks        []string
	LogRatios     []float64
	GeometricMean float64
}

// Pair uses only matched complete blocks and rejects duplicate or invalid input.
// A positive oriented log ratio favors the treatment for either direction.
func Pair(observations []Observation, control, treatment string, lowerIsBetter bool) (Paired, error) {
	if control == "" || treatment == "" || control == treatment {
		return Paired{}, errors.New("invalid arms")
	}

	blocks := map[string]map[string]float64{}
	if err := indexObservations(observations, control, treatment, blocks); err != nil {
		return Paired{}, err
	}

	names := make([]string, 0, len(blocks))
	for name, b := range blocks {
		if len(b) != 2 {
			return Paired{}, fmt.Errorf("missing pair in %s", name)
		}

		names = append(names, name)
	}

	sort.Strings(names)

	if len(names) == 0 {
		return Paired{}, errors.New("no paired blocks")
	}

	result := Paired{Blocks: names}
	sum := 0.0

	for _, name := range names {
		b := blocks[name]

		v := math.Log(b[treatment]) - math.Log(b[control])
		if lowerIsBetter {
			v = -v
		}

		result.LogRatios = append(result.LogRatios, v)
		sum += v
	}

	result.GeometricMean = math.Exp(sum / float64(len(names)))

	return result, nil
}

func indexObservations(
	observations []Observation,
	control, treatment string,
	blocks map[string]map[string]float64,
) error {
	for _, o := range observations {
		if o.Block == "" || (o.Arm != control && o.Arm != treatment) || math.IsNaN(o.Value) || math.IsInf(o.Value, 0) ||
			o.Value <= 0 {
			return errors.New("invalid observation")
		}

		if blocks[o.Block] == nil {
			blocks[o.Block] = map[string]float64{}
		}

		if _, ok := blocks[o.Block][o.Arm]; ok {
			return fmt.Errorf("duplicate observation in %s", o.Block)
		}

		blocks[o.Block][o.Arm] = o.Value
	}

	return nil
}

// Bootstrap returns geometric means using caller-frozen paired resample indices.
func Bootstrap(logRatios []float64, indices [][]int) ([]float64, error) {
	if len(logRatios) == 0 || len(indices) == 0 {
		return nil, errors.New("missing samples")
	}

	result := make([]float64, 0, len(indices))
	for _, sample := range indices {
		if len(sample) != len(logRatios) {
			return nil, errors.New("wrong bootstrap sample size")
		}

		sum := 0.0

		for _, i := range sample {
			if i < 0 || i >= len(logRatios) || math.IsNaN(logRatios[i]) || math.IsInf(logRatios[i], 0) {
				return nil, errors.New("invalid bootstrap index or value")
			}

			sum += logRatios[i]
		}

		result = append(result, math.Exp(sum/float64(len(sample))))
	}

	return result, nil
}
