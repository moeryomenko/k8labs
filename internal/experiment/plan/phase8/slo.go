package phase8

import (
	"errors"
	"math"
	"regexp"
	"strconv"
)

type SLO struct {
	MaxP99LatencyMS      float64
	MinThroughputRPS     float64
	MaxErrorRatio        float64
	MinAvailabilityRatio float64
}

type Observation struct {
	P50LatencyMS, P99LatencyMS, ThroughputRPS, ErrorRatio, AvailabilityRatio *float64
	CPUUsageMillicores, ThrottledMSPerSecond                                 *float64
	CompletedRequests                                                        int
	LoadgenValid                                                             bool
	LoadgenInvalidReason                                                     string
	TargetReached                                                            bool
}

var failedRequests = regexp.MustCompile(`^(\d+) of (\d+) requests failed`)

// EvaluateSLO separates missing or invalid measurements from service breaches.
func EvaluateSLO(o Observation, s SLO) (Outcome, error) {
	if err := validateSLOThresholds(s); err != nil {
		return Invalid, err
	}

	if !o.LoadgenValid {
		if o.CompletedRequests > 0 && o.TargetReached {
			match := failedRequests.FindStringSubmatch(o.LoadgenInvalidReason)
			if len(match) == 3 {
				failed, e1 := strconv.ParseUint(match[1], 10, 64)

				total, e2 := strconv.ParseUint(match[2], 10, 64)
				if e1 == nil && e2 == nil && total > 0 && float64(failed)/float64(total) >= 0.5 {
					return BreachesSLO, nil
				}
			}
		}

		return Invalid, nil
	}

	return evaluateSLOMeasurements(o, s)
}

func validateSLOThresholds(s SLO) error {
	thresholds := []float64{s.MaxP99LatencyMS, s.MinThroughputRPS, s.MaxErrorRatio, s.MinAvailabilityRatio}
	for _, value := range thresholds {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("non-finite SLO")
		}
	}

	if s.MaxP99LatencyMS <= 0 || s.MinThroughputRPS < 0 || s.MaxErrorRatio < 0 || s.MaxErrorRatio > 1 ||
		s.MinAvailabilityRatio < 0 ||
		s.MinAvailabilityRatio > 1 {
		return errors.New("invalid SLO")
	}

	return nil
}

func evaluateSLOMeasurements(o Observation, s SLO) (Outcome, error) {
	if o.CompletedRequests < 1 {
		return Invalid, nil
	}

	values := []*float64{
		o.P50LatencyMS,
		o.P99LatencyMS,
		o.ThroughputRPS,
		o.ErrorRatio,
		o.AvailabilityRatio,
		o.CPUUsageMillicores,
		o.ThrottledMSPerSecond,
	}
	for _, value := range values {
		if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
			return Invalid, nil
		}
	}

	if *o.P99LatencyMS > s.MaxP99LatencyMS || *o.ThroughputRPS < s.MinThroughputRPS || *o.ErrorRatio > s.MaxErrorRatio ||
		*o.AvailabilityRatio < s.MinAvailabilityRatio {
		return BreachesSLO, nil
	}

	return MeetsSLO, nil
}
