package phase8

import (
	"errors"
	"fmt"
	"math"
)

type Outcome string

const (
	MeetsSLO    Outcome = "meets-slo"
	BreachesSLO Outcome = "breaches-slo"
	Invalid     Outcome = "invalid"
)

type Trial struct {
	LimitMillicores int     `json:"limit_millicores"`
	Outcome         Outcome `json:"outcome"`
	Reason          string  `json:"reason,omitempty"`
}

type Bracket struct {
	PassingMillicores      int     `json:"passing_millicores"`
	FailingBelowMillicores *int    `json:"failing_below_millicores"`
	Trials                 []Trial `json:"trials"`
	Stop                   string  `json:"stop"`
	NodeCapacityMillicores int     `json:"node_capacity_millicores"`
}

// PlanLimits mirrors the legacy ascending multiplicative search, bounded by
// node capacity and the trial budget. It never schedules a measurement.
func PlanLimits(minimum, capacity int, growth float64, maxCells int) ([]int, error) {
	if minimum < 1 || capacity < minimum || maxCells < 1 || maxCells > 100000 || math.IsNaN(growth) ||
		math.IsInf(growth, 0) ||
		growth <= 1 {
		return nil, errors.New("invalid pilot bounds")
	}

	return buildLimitSeries(minimum, capacity, growth, maxCells)
}

func buildLimitSeries(minimum, capacity int, growth float64, maxCells int) ([]int, error) {
	limits := make([]int, 0, maxCells)
	current := float64(minimum)

	for len(limits) < maxCells {
		var limit int

		switch {
		case current >= float64(capacity):
			limit = capacity
		case current >= 100:
			limit = int(current/10+0.5) * 10
		default:
			limit = int(current + 0.5)
		}

		if limit < minimum {
			limit = minimum
		}

		if limit > capacity {
			limit = capacity
		}

		if len(limits) > 0 && limit <= limits[len(limits)-1] {
			break
		}

		limits = append(limits, limit)
		if limit == capacity {
			break
		}

		current *= growth
	}

	return limits, nil
}

// EvaluateTrials rejects incomplete, unordered and unschedulable brackets.
func EvaluateTrials(trials []Trial, capacity int) (Bracket, error) {
	if len(trials) == 0 || capacity < 1 {
		return Bracket{}, errors.New("no admissible trials")
	}

	return evaluateOrderedTrials(trials, capacity)
}

func evaluateOrderedTrials(trials []Trial, capacity int) (Bracket, error) {
	var failing *int

	passing := 0

	previousLimit := 0
	for _, trial := range trials {
		if err := validateTrial(trial, capacity, previousLimit); err != nil {
			return Bracket{}, err
		}

		previousLimit = trial.LimitMillicores
		if passing == 0 {
			if trial.Outcome == MeetsSLO {
				passing = trial.LimitMillicores
			}

			if trial.Outcome == BreachesSLO {
				v := trial.LimitMillicores
				failing = &v
			}
		}
	}

	if passing == 0 {
		return Bracket{}, errors.New("no admissible limit met the SLO")
	}

	stop := "meets-slo"
	if passing == capacity {
		stop = "capacity-reached"
	}

	return Bracket{
		PassingMillicores:      passing,
		FailingBelowMillicores: failing,
		Trials:                 append([]Trial(nil), trials...),
		Stop:                   stop,
		NodeCapacityMillicores: capacity,
	}, nil
}

func validateTrial(trial Trial, capacity, previousLimit int) error {
	if trial.LimitMillicores < 1 || trial.LimitMillicores > capacity ||
		(previousLimit > 0 && trial.LimitMillicores <= previousLimit) {
		return fmt.Errorf("invalid trial limit %d", trial.LimitMillicores)
	}

	if trial.Outcome != MeetsSLO && trial.Outcome != BreachesSLO && trial.Outcome != Invalid {
		return errors.New("unknown trial outcome")
	}

	return nil
}
