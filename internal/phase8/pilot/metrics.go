package pilot

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type CgroupSample struct {
	AtSeconds                                           float64
	Periods, ThrottledPeriods, ThrottledUsec, UsageUsec uint64
}

type CPUMetrics struct{ ThrottleRatio, ThrottledMSPerSecond, CPUUsageMillicores, CPULimitMillicores, Periods, PeriodsThrottled, ElapsedSeconds float64 }

type LoadReport struct {
	P50LatencyMS, P99LatencyMS, AchievedRateRPS, ErrorRatio *float64
	Completed, Errors                                       int
	Valid                                                   bool
	InvalidReason                                           string
}

// ObservationFrom retains the target-reach witness and missing values.
func ObservationFrom(load LoadReport, cpu CPUMetrics, targetReached *bool) (Observation, error) {
	if load.Completed < 0 || load.Errors < 0 || load.Errors > load.Completed {
		return Observation{}, errors.New("invalid completed/error counts")
	}

	var availability *float64

	if load.Completed > 0 {
		value := 1 - float64(load.Errors)/float64(load.Completed)
		availability = &value
	}

	usage, throttled := cpu.CPUUsageMillicores, cpu.ThrottledMSPerSecond
	if !finite(usage) || !finite(throttled) || usage < 0 || throttled < 0 {
		return Observation{}, errors.New("invalid CPU metrics")
	}

	return Observation{
		P50LatencyMS:         load.P50LatencyMS,
		P99LatencyMS:         load.P99LatencyMS,
		ThroughputRPS:        load.AchievedRateRPS,
		ErrorRatio:           load.ErrorRatio,
		AvailabilityRatio:    availability,
		CPUUsageMillicores:   &usage,
		ThrottledMSPerSecond: &throttled,
		CompletedRequests:    load.Completed,
		LoadgenValid:         load.Valid,
		LoadgenInvalidReason: load.InvalidReason,
		TargetReached:        targetReached,
	}, nil
}

// ParseCPUStat tolerates unknown kernel fields but rejects missing, duplicate
// or malformed required counters so measurements cannot be silently reused.
func ParseCPUStat(raw string, at float64) (CgroupSample, error) {
	if !finite(at) {
		return CgroupSample{}, errors.New("invalid sample time")
	}

	values := map[string]uint64{}
	required := map[string]bool{"usage_usec": true, "nr_periods": true, "nr_throttled": true, "throttled_usec": true}

	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !required[fields[0]] {
			continue
		}

		if len(fields) != 2 {
			return CgroupSample{}, fmt.Errorf("invalid counter %s", fields[0])
		}

		if _, ok := values[fields[0]]; ok {
			return CgroupSample{}, fmt.Errorf("duplicate counter %s", fields[0])
		}

		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return CgroupSample{}, fmt.Errorf("invalid counter %s", fields[0])
		}

		values[fields[0]] = v
	}

	for name := range required {
		if _, ok := values[name]; !ok {
			return CgroupSample{}, fmt.Errorf("cpu.stat is missing %s", name)
		}
	}

	return CgroupSample{
		AtSeconds:        at,
		UsageUsec:        values["usage_usec"],
		Periods:          values["nr_periods"],
		ThrottledPeriods: values["nr_throttled"],
		ThrottledUsec:    values["throttled_usec"],
	}, nil
}

func DeriveCPUMetrics(before, after CgroupSample, limit int) (CPUMetrics, error) {
	elapsed, err := validateCgroupElapsed(before, after, limit)
	if err != nil {
		return CPUMetrics{}, err
	}

	if cgroupCountersDecreased(before, after) {
		return CPUMetrics{}, errors.New("cgroup counters decreased; container may have been replaced")
	}

	usage := float64(after.UsageUsec-before.UsageUsec) / elapsed / 1000

	throttled := float64(after.ThrottledUsec-before.ThrottledUsec) / elapsed / 1000
	if !finite(usage) || !finite(throttled) {
		return CPUMetrics{}, errors.New("cgroup rate overflow")
	}

	ratio := throttled / 1000
	if ratio > 1 {
		ratio = 1
	}

	return CPUMetrics{
		ThrottleRatio:        ratio,
		ThrottledMSPerSecond: throttled,
		CPUUsageMillicores:   usage,
		CPULimitMillicores:   float64(limit),
		Periods:              float64(after.Periods - before.Periods),
		PeriodsThrottled:     float64(after.ThrottledPeriods - before.ThrottledPeriods),
		ElapsedSeconds:       elapsed,
	}, nil
}

func validateCgroupElapsed(before, after CgroupSample, limit int) (float64, error) {
	elapsed := after.AtSeconds - before.AtSeconds
	if !finite(elapsed) || elapsed <= 0 || limit < 1 {
		return 0, errors.New("invalid cgroup time or limit")
	}

	return elapsed, nil
}

func cgroupCountersDecreased(before, after CgroupSample) bool {
	return after.UsageUsec < before.UsageUsec || after.ThrottledUsec < before.ThrottledUsec ||
		after.Periods < before.Periods ||
		after.ThrottledPeriods < before.ThrottledPeriods
}
