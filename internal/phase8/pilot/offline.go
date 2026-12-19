package pilot

import (
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

// OfflineInput records supplied measurements; it does not dispatch workloads.
type OfflineInput struct {
	Format                 string               `json:"format"`
	NodeCapacityMillicores int                  `json:"node_capacity_millicores"`
	MinLimitMillicores     int                  `json:"min_limit_millicores"`
	MaxLimitMillicores     int                  `json:"max_limit_millicores"`
	Growth                 float64              `json:"growth"`
	MaxCells               int                  `json:"max_cells"`
	SLO                    OfflineSLO           `json:"slo"`
	Measurements           []OfflineMeasurement `json:"measurements"`
}
type OfflineSLO struct {
	MaxP99LatencyMS      *float64 `json:"max_p99_latency_ms"`
	MinThroughputRPS     *float64 `json:"min_throughput_rps"`
	MaxErrorRatio        *float64 `json:"max_error_ratio"`
	MinAvailabilityRatio *float64 `json:"min_availability_ratio"`
}
type OfflineMeasurement struct {
	LimitMillicores int            `json:"limit_millicores"`
	Before          *OfflineSample `json:"before"`
	After           *OfflineSample `json:"after"`
	Load            *OfflineLoad   `json:"load"`
	TargetReached   *bool          `json:"target_reached"`
}
type OfflineSample struct {
	AtSeconds        *float64 `json:"at_seconds"`
	Periods          *uint64  `json:"nr_periods"`
	ThrottledPeriods *uint64  `json:"nr_throttled"`
	ThrottledUsec    *uint64  `json:"throttled_usec"`
	UsageUsec        *uint64  `json:"usage_usec"`
}
type OfflineLoad struct {
	P50LatencyMS    *float64 `json:"p50_latency_ms"`
	P99LatencyMS    *float64 `json:"p99_latency_ms"`
	AchievedRateRPS *float64 `json:"achieved_rate_rps"`
	ErrorRatio      *float64 `json:"error_ratio"`
	Completed       *int     `json:"completed"`
	Errors          *int     `json:"errors"`
	Valid           *bool    `json:"valid"`
	InvalidReason   string   `json:"invalid_reason"`
}

func (s *OfflineSample) sample() (CgroupSample, error) {
	if s == nil || s.AtSeconds == nil || s.Periods == nil || s.ThrottledPeriods == nil || s.ThrottledUsec == nil ||
		s.UsageUsec == nil {
		return CgroupSample{}, errors.New("missing cgroup counter")
	}

	return CgroupSample{*s.AtSeconds, *s.Periods, *s.ThrottledPeriods, *s.ThrottledUsec, *s.UsageUsec}, nil
}

type OfflineReport struct {
	Format        string          `json:"format"`
	Scope         string          `json:"scope"`
	PlannedLimits []int           `json:"planned_limits_millicores"`
	Trials        []phase8.Trial  `json:"trials"`
	Bracket       *phase8.Bracket `json:"bracket"`
	Error         *string         `json:"error"`
}

// AnalyzeOffline derives a bounded bracket from explicitly supplied evidence.
// It makes no claim that the evidence was collected on an owned cluster.
func AnalyzeOffline(input OfflineInput) (OfflineReport, error) {
	if input.Format != "k8labs.phase8-pilot-input/v1" || input.NodeCapacityMillicores < 1 ||
		input.MaxLimitMillicores > 250 ||
		input.MaxCells < 1 ||
		input.MaxCells > 2 {
		return OfflineReport{}, errors.New("invalid pilot input or active budget")
	}

	return evaluateOfflineTrials(input)
}

func evaluateOfflineTrials(input OfflineInput) (OfflineReport, error) {
	capLimit := min(input.NodeCapacityMillicores, input.MaxLimitMillicores)

	limits, err := phase8.PlanLimits(input.MinLimitMillicores, capLimit, input.Growth, input.MaxCells)
	if err != nil {
		return OfflineReport{}, err
	}

	slo, sloErr := validateOfflineInputs(input, limits)
	if sloErr != nil {
		return OfflineReport{}, sloErr
	}

	report := OfflineReport{
		Format:        "k8labs.phase8-pilot-report/v1",
		Scope:         "offline supplied measurements",
		PlannedLimits: limits,
	}
	for i, m := range input.Measurements {
		if err := validateOfflineMeasurement(limits, i, m); err != nil {
			return OfflineReport{}, err
		}

		outcome, reason, outcomeErr := evaluateOfflineMeasurement(slo, m)
		if outcomeErr != nil {
			return OfflineReport{}, outcomeErr
		}

		report.Trials = append(
			report.Trials,
			phase8.Trial{LimitMillicores: m.LimitMillicores, Outcome: outcome, Reason: reason},
		)
		if outcome == phase8.MeetsSLO && i != len(input.Measurements)-1 {
			return OfflineReport{}, errors.New("measurements continue after first passing cell")
		}
	}

	bracket, err := EvaluateTrials(report.Trials, input.NodeCapacityMillicores)
	if err != nil {
		reason := err.Error()
		report.Error = &reason

		return report, nil
	}

	report.Bracket = &bracket

	return report, nil
}

func evaluateOfflineMeasurement(slo SLO, m OfflineMeasurement) (phase8.Outcome, string, error) {
	before, err := m.Before.sample()
	if err != nil {
		return "", "", err
	}

	after, err := m.After.sample()
	if err != nil {
		return "", "", err
	}

	if m.Load.Completed == nil || m.Load.Errors == nil || m.Load.Valid == nil {
		return "", "", errors.New("missing load report fields")
	}

	cpu, err := DeriveCPUMetrics(before, after, m.LimitMillicores)
	if err != nil {
		return "", "", err
	}

	load := LoadReport{
		m.Load.P50LatencyMS,
		m.Load.P99LatencyMS,
		m.Load.AchievedRateRPS,
		m.Load.ErrorRatio,
		*m.Load.Completed,
		*m.Load.Errors,
		*m.Load.Valid,
		m.Load.InvalidReason,
	}

	obs, err := ObservationFrom(load, cpu, m.TargetReached)
	if err != nil {
		return "", "", err
	}

	outcome, reason, err := Verdict(obs, slo, nil, .5)
	if err != nil {
		return "", "", err
	}

	return outcome, reason, nil
}

func validateOfflineMeasurement(limits []int, i int, m OfflineMeasurement) error {
	if m.LimitMillicores != limits[i] || m.Before == nil || m.After == nil || m.Load == nil || m.TargetReached == nil {
		return fmt.Errorf("missing or out-of-order measurement %d", i+1)
	}

	if !*m.TargetReached {
		return fmt.Errorf("target was not reached for measurement %d", i+1)
	}

	return nil
}

func validateOfflineInputs(input OfflineInput, limits []int) (SLO, error) {
	if input.SLO.MaxP99LatencyMS == nil || input.SLO.MinThroughputRPS == nil || input.SLO.MaxErrorRatio == nil ||
		input.SLO.MinAvailabilityRatio == nil {
		return SLO{}, errors.New("missing SLO threshold")
	}

	slo := SLO{
		*input.SLO.MaxP99LatencyMS,
		*input.SLO.MinThroughputRPS,
		*input.SLO.MaxErrorRatio,
		*input.SLO.MinAvailabilityRatio,
	}
	if err := validateSLO(slo, .5); err != nil {
		return SLO{}, err
	}

	if len(input.Measurements) == 0 || len(input.Measurements) > len(limits) {
		return SLO{}, errors.New("invalid measurement count")
	}

	return slo, nil
}
