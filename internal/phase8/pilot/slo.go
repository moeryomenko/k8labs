// Package pilot implements offline Phase 8 measurement decisions.
package pilot

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

type (
	SLO         struct{ MaxP99LatencyMS, MinThroughputRPS, MaxErrorRatio, MinAvailabilityRatio float64 }
	Observation struct {
		P50LatencyMS, P99LatencyMS, ThroughputRPS, ErrorRatio, AvailabilityRatio, CPUUsageMillicores, ThrottledMSPerSecond *float64
		CompletedRequests                                                                                                  int
		LoadgenValid                                                                                                       bool
		LoadgenInvalidReason                                                                                               string
		TargetReached                                                                                                      *bool
	}
)

var failedRequests = regexp.MustCompile(`^(\d+) of (\d+) requests failed`)

// Verdict treats missing measurements and generator failures as invalid. A
// reached target with a high failed-request share is a service breach.
func validateSLO(slo SLO, threshold float64) error {
	if !finite(threshold) || threshold < 0 || threshold > 1 {
		return errors.New("invalid_error_share must be within 0..=1")
	}

	if invalidSLOThresholds(slo) {
		return errors.New("invalid SLO")
	}

	return nil
}

func invalidSLOThresholds(slo SLO) bool {
	return !finite(slo.MaxP99LatencyMS) || slo.MaxP99LatencyMS <= 0 || !finite(slo.MinThroughputRPS) ||
		slo.MinThroughputRPS < 0 ||
		!finite(slo.MaxErrorRatio) ||
		slo.MaxErrorRatio < 0 ||
		slo.MaxErrorRatio > 1 ||
		!finite(slo.MinAvailabilityRatio) ||
		slo.MinAvailabilityRatio < 0 ||
		slo.MinAvailabilityRatio > 1
}

func Verdict(o Observation, slo SLO, required []string, threshold float64) (phase8.Outcome, string, error) {
	if err := validateSLO(slo, threshold); err != nil {
		return "", "", err
	}

	if !o.LoadgenValid {
		reason := o.LoadgenInvalidReason
		if reason == "" {
			reason = "load generator reported the run invalid"
		}

		return classifyLoadFailure(o, threshold, reason)
	}

	if o.CompletedRequests < 1 {
		return phase8.Invalid, "no requests completed in the measured window", nil
	}

	fields := map[string]*float64{
		"p50_latency_ms":          o.P50LatencyMS,
		p99LatencyMetric:          o.P99LatencyMS,
		throughputMetric:          o.ThroughputRPS,
		errorRatioMetric:          o.ErrorRatio,
		fieldAvailabilityRatio:    o.AvailabilityRatio,
		"cpu_usage_millicores":    o.CPUUsageMillicores,
		"throttled_ms_per_second": o.ThrottledMSPerSecond,
	}
	if required == nil {
		required = []string{
			"p50_latency_ms",
			p99LatencyMetric,
			throughputMetric,
			errorRatioMetric,
			fieldAvailabilityRatio,
			"cpu_usage_millicores",
			"throttled_ms_per_second",
		}
	}

	return evaluateSLO(o, slo, required, fields)
}

func classifyLoadFailure(o Observation, threshold float64, reason string) (phase8.Outcome, string, error) {
	if o.CompletedRequests > 0 && o.TargetReached != nil && *o.TargetReached {
		m := failedRequests.FindStringSubmatch(reason)
		if m != nil {
			n, e1 := strconv.ParseUint(m[1], 10, 64)

			d, e2 := strconv.ParseUint(m[2], 10, 64)
			if e1 == nil && e2 == nil && d > 0 && n <= d {
				share := float64(n) / float64(d)
				if share >= threshold {
					return phase8.BreachesSLO, fmt.Sprintf(
						"service failed %.1f%% of offered requests, at or above the %.0f%% breach threshold: %s",
						share*100,
						threshold*100,
						reason,
					), nil
				}
			}
		}
	}

	return phase8.Invalid, "load generator invalid: " + reason, nil
}

func evaluateSLO(
	o Observation,
	slo SLO,
	required []string,
	fields map[string]*float64,
) (phase8.Outcome, string, error) {
	missing, missingErr := collectSLOFields(required, fields)
	if missingErr != nil {
		return "", "", missingErr
	}

	if len(missing) > 0 {
		return phase8.Invalid, "missing measurement(s): " + strings.Join(missing, ", "), nil
	}

	for _, name := range []string{p99LatencyMetric, throughputMetric, errorRatioMetric, fieldAvailabilityRatio} {
		if !finite(*fields[name]) {
			return phase8.Invalid, fmt.Sprintf("%s is not finite (%v)", name, *fields[name]), nil
		}
	}

	var breaches []string
	if *o.P99LatencyMS > slo.MaxP99LatencyMS {
		breaches = append(breaches, fmt.Sprintf("p99 %.1f ms > %.1f ms", *o.P99LatencyMS, slo.MaxP99LatencyMS))
	}

	if *o.ThroughputRPS < slo.MinThroughputRPS {
		breaches = append(breaches, fmt.Sprintf("throughput %.1f rps < %.1f rps", *o.ThroughputRPS, slo.MinThroughputRPS))
	}

	if *o.ErrorRatio > slo.MaxErrorRatio {
		breaches = append(breaches, fmt.Sprintf("error ratio %.4f > %.4f", *o.ErrorRatio, slo.MaxErrorRatio))
	}

	if *o.AvailabilityRatio < slo.MinAvailabilityRatio {
		breaches = append(breaches, fmt.Sprintf("availability %.4f < %.4f", *o.AvailabilityRatio, slo.MinAvailabilityRatio))
	}

	if len(breaches) > 0 {
		return phase8.BreachesSLO, strings.Join(breaches, "; "), nil
	}

	return phase8.MeetsSLO, "all objectives met", nil
}

func collectSLOFields(required []string, fields map[string]*float64) ([]string, error) {
	var missing []string

	for _, name := range required {
		value, ok := fields[name]
		if !ok {
			return nil, fmt.Errorf("unknown required field %q", name)
		}

		if value == nil {
			missing = append(missing, name)
		}
	}
	// These four fields are always needed to evaluate objectives.
	for _, name := range []string{p99LatencyMetric, throughputMetric, errorRatioMetric, fieldAvailabilityRatio} {
		if fields[name] == nil && !contains(missing, name) {
			missing = append(missing, name)
		}
	}

	return missing, nil
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}

	return false
}
