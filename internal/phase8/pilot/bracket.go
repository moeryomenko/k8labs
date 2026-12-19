package pilot

import (
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

// EvaluateTrials preserves the pilot's distinction between unusable
// measurements and a measured but unsatisfiable objective.
func EvaluateTrials(trials []phase8.Trial, capacity int) (phase8.Bracket, error) {
	if len(trials) == 0 {
		return phase8.Bracket{}, errors.New("no trials were recorded")
	}

	if capacity < 1 {
		return phase8.Bracket{}, errors.New("invalid node capacity")
	}

	var previousLimit int

	for i, trial := range trials {
		if trial.LimitMillicores < 1 {
			return phase8.Bracket{}, errors.New("invalid trial limit")
		}

		if i > 0 && trial.LimitMillicores <= previousLimit {
			return phase8.Bracket{}, errors.New("trial limits must strictly increase")
		}

		if trial.LimitMillicores > capacity {
			return phase8.Bracket{}, fmt.Errorf("trial limit %dm exceeds node capacity %dm", trial.LimitMillicores, capacity)
		}

		previousLimit = trial.LimitMillicores
	}

	bracket, err := phase8.EvaluateTrials(trials, capacity)
	if err == nil {
		return bracket, nil
	}

	return classifyTrials(trials, capacity, err)
}

func classifyTrials(trials []phase8.Trial, capacity int, err error) (phase8.Bracket, error) {
	allInvalid := true
	anyPass := false

	for _, trial := range trials {
		allInvalid = allInvalid && trial.Outcome == phase8.Invalid
		anyPass = anyPass || trial.Outcome == phase8.MeetsSLO
	}

	if allInvalid {
		return phase8.Bracket{}, errors.New("every trial was invalid; the measurement chain never produced usable data")
	}

	if !anyPass { // Keep structural errors distinct from a valid, unsatisfiable series.
		for _, trial := range trials {
			if trial.LimitMillicores < 1 || (trial.Outcome != phase8.BreachesSLO && trial.Outcome != phase8.Invalid) {
				return phase8.Bracket{}, err
			}
		}

		return phase8.Bracket{}, fmt.Errorf(
			"unsatisfiable: no admissible limit met the SLO, highest tried was %dm against node capacity %dm",
			trials[len(trials)-1].LimitMillicores,
			capacity,
		)
	}

	return phase8.Bracket{}, err
}
