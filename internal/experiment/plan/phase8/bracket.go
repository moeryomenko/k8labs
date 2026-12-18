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
	if minimum < 1 || capacity < minimum || maxCells < 1 || maxCells > 100000 || math.IsNaN(growth) || math.IsInf(growth, 0) || growth <= 1 {
		return nil, errors.New("invalid pilot bounds")
	}
	limits := make([]int, 0, maxCells)
	current := float64(minimum)
	for len(limits) < maxCells {
		var limit int
		if current >= float64(capacity) {
			limit = capacity
		} else if current >= 100 {
			limit = int(current/10+0.5) * 10
		} else {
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
	var failing *int
	passing := 0
	for i, trial := range trials {
		if trial.LimitMillicores < 1 || trial.LimitMillicores > capacity || (i > 0 && trial.LimitMillicores <= trials[i-1].LimitMillicores) {
			return Bracket{}, fmt.Errorf("invalid trial limit %d", trial.LimitMillicores)
		}
		if trial.Outcome != MeetsSLO && trial.Outcome != BreachesSLO && trial.Outcome != Invalid {
			return Bracket{}, errors.New("unknown trial outcome")
		}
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
	return Bracket{PassingMillicores: passing, FailingBelowMillicores: failing, Trials: append([]Trial(nil), trials...), Stop: stop, NodeCapacityMillicores: capacity}, nil
}
