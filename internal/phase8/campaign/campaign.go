// Package campaign adapts scalar factor levels to the versioned Go planner.
package campaign

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

type Factor struct {
	Name   string
	Levels []any
}
type Plan struct {
	Format       string           `json:"format"`
	Ordering     string           `json:"ordering"`
	Design       string           `json:"design"`
	FullCells    int              `json:"full_cells"`
	PlannedCells int              `json:"planned_cells"`
	Cells        []map[string]any `json:"cells"`
	TotalTrials  int              `json:"total_trials"`
	Seed         int64            `json:"seed"`
	Repetitions  int              `json:"repetitions"`
	Preview      map[string]int64 `json:"preview"`
}

// Compile creates an offline preview; its ordering is explicitly versioned
// and is not the historical Python random order.
func Compile(factors []Factor, cfg phase8.Config) (Plan, error) {
	indexed := make([]phase8.Factor, 0, len(factors))

	lookup := make(map[string][]any, len(factors))
	for _, f := range factors {
		seen := map[string]bool{}

		indices := make([]int, len(f.Levels))
		for i, level := range f.Levels {
			key, err := scalarKey(level)
			if err != nil {
				return Plan{}, fmt.Errorf("factor %q: %w", f.Name, err)
			}

			if seen[key] {
				return Plan{}, errors.New("factor levels must be unique")
			}

			seen[key] = true
			indices[i] = i
		}

		indexed = append(indexed, phase8.Factor{Name: f.Name, Levels: indices})
		lookup[f.Name] = append([]any(nil), f.Levels...)
	}

	compiled, err := phase8.Compile(indexed, cfg)
	if err != nil {
		return Plan{}, err
	}

	cells := make([]map[string]any, len(compiled.Cells))
	for i, cell := range compiled.Cells {
		cells[i] = make(map[string]any, len(cell))
		for name, index := range cell {
			cells[i][name] = lookup[name][index]
		}
	}

	return Plan{
		Format:       "k8labs.phase8-scalar-preview/v1",
		Ordering:     compiled.Ordering,
		Design:       compiled.Design,
		FullCells:    compiled.FullCells,
		PlannedCells: len(cells),
		Cells:        cells,
		TotalTrials:  compiled.TotalTrials,
		Seed:         compiled.Seed,
		Repetitions:  compiled.Repetitions,
		Preview: map[string]int64{
			"full_trials":                     int64(compiled.FullCells) * int64(cfg.Repetitions),
			"planned_trials":                  int64(compiled.TotalTrials),
			"estimated_seconds":               compiled.EstimatedSeconds,
			"estimated_cpu_millicore_seconds": compiled.EstimatedCPUMillicoreSeconds,
		},
	}, nil
}

func scalarKey(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case string:
		return "string:" + x, nil
	case bool:
		if x {
			return "number:1", nil
		}

		return "number:0", nil
	case json.Number:
		return parseNumericKey(x)
	case int:
		return "number:" + strconv.Itoa(x), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", errors.New("invalid numeric level")
		}

		return numericKey(strconv.FormatFloat(x, 'g', -1, 64))
	default:
		return "", errors.New("factor levels must be scalar JSON values")
	}
}

func parseNumericKey(x json.Number) (string, error) {
	f, err := strconv.ParseFloat(string(x), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return "", errors.New("invalid numeric level")
	}

	return numericKey(string(x))
}

func numericKey(s string) (string, error) {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", errors.New("invalid numeric level")
	}

	return "number:" + r.RatString(), nil
}
