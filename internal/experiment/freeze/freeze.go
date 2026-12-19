// Package freeze checks individual quota campaign inputs. Admission also requires
// independent provenance, binding and pilot coverage verification.
package freeze

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

type Quota struct {
	Workload      string  `json:"workload"`
	CPULimit      string  `json:"cpu_limit"`
	ObservedRatio float64 `json:"observed_throttled_period_ratio"`
}
type Quotas struct {
	SchemaVersion    int     `json:"schema_version"`
	Kind             string  `json:"kind"`
	ControlScheduler string  `json:"control_scheduler"`
	Quotas           []Quota `json:"quotas"`
}
type SampleSize struct {
	SchemaVersion int    `json:"schema_version"`
	Workload      string `json:"workload"`
	Blocks        int    `json:"blocks"`
	Provenance    string `json:"provenance"`
}

// ValidateQuota rejects incomplete, unhealthy or unverified control freezes.
func ValidateQuota(q Quotas) error {
	if q.SchemaVersion != 1 || q.Kind != "frozen-cpu-quotas" || q.ControlScheduler != "eevdf" {
		return errors.New("unsupported quota freeze")
	}

	required := map[string]bool{
		"http":              false,
		"ffmpeg":            false,
		"postgres":          false,
		"stress-ng":         false,
		"mixed-http-ffmpeg": false,
	}
	for _, v := range q.Quotas {
		seen, ok := required[v.Workload]
		if !ok || seen {
			return fmt.Errorf("unknown or duplicate workload %q", v.Workload)
		}

		if err := validateQuotaObservation(v); err != nil {
			return err
		}

		required[v.Workload] = true
	}

	for workload, seen := range required {
		if !seen {
			return fmt.Errorf("missing quota for %s", workload)
		}
	}

	return nil
}

func validateQuotaObservation(v Quota) error {
	if strings.TrimSpace(v.CPULimit) == "" || math.IsNaN(v.ObservedRatio) || math.IsInf(v.ObservedRatio, 0) ||
		v.ObservedRatio < 0.1 ||
		v.ObservedRatio > 1 ||
		(v.Workload != "stress-ng" && v.ObservedRatio > 0.9) {
		return fmt.Errorf("invalid quota evidence for %s", v.Workload)
	}

	cpu, err := resource.ParseQuantity(v.CPULimit)
	if err != nil || cpu.Sign() <= 0 {
		return fmt.Errorf("invalid CPU quantity for %s", v.Workload)
	}

	return nil
}

// ValidateSampleSize applies the confirmatory floor and balance constraint.
func ValidateSampleSize(s SampleSize) error {
	if s.SchemaVersion != 1 || s.Workload == "" || s.Provenance == "" || s.Blocks < 12 || s.Blocks%12 != 0 {
		return errors.New("invalid sample-size freeze")
	}

	return nil
}

// ValidateReadback refuses a rendered quota that differs from admitted readback.
func ValidateReadback(rendered, admitted, readback string) error {
	if rendered == "" || rendered != admitted || admitted != readback {
		return errors.New("quota render, admission and readback differ")
	}

	return nil
}

type CPUPolicy struct {
	Workload      string            `json:"workload"`
	FitMillicores int               `json:"fit_millicores"`
	LowMillicores int               `json:"low_millicores"`
	Status        string            `json:"status"`
	Evidence      []json.RawMessage `json:"evidence"`
}
type CPUPolicies struct {
	Protocol string      `json:"protocol"`
	Status   string      `json:"status"`
	Policies []CPUPolicy `json:"policies"`
}
type CPUValues struct {
	FitMillicores int `json:"fit_millicores"`
	LowMillicores int `json:"low_millicores"`
}

type CPUSizeScenario struct {
	Workload           string `json:"workload"`
	Family             string `json:"family"`
	Condition          string `json:"condition"`
	Status             string `json:"status"`
	ConfirmatoryBlocks int    `json:"confirmatory_blocks"`
}

type CPUSize struct {
	Protocol  string            `json:"protocol"`
	Phase     string            `json:"phase"`
	Status    string            `json:"status"`
	Synthetic bool              `json:"synthetic"`
	Scenarios []CPUSizeScenario `json:"scenarios"`
}

// ValidateCPUSize requires all sixteen planned workload/family scenarios.
func ValidateCPUSize(size CPUSize) error {
	if size.Protocol != cpuLimitsV1Label || size.Phase != "pilot" || size.Status != statusPASS {
		return errors.New("CPU sample-size freeze is missing or failed")
	}

	return validateWorkloadSizes(size)
}

func validateWorkloadSizes(size CPUSize) error {
	workloads := map[string]bool{workloadCpuBound: true, valueIoBound: true, valueMemoryBound: true, modeHybrid: true}
	families := map[string]string{
		"limit_effect":            modeSolo,
		"throttle_gap":            modeSolo,
		"request_weight":          "contention",
		"guaranteed_vs_burstable": "contention",
	}
	seen := make(map[string]bool)

	for _, scenario := range size.Scenarios {
		condition, ok := families[scenario.Family]

		key := scenario.Workload + "/" + scenario.Family
		if !ok || !workloads[scenario.Workload] || scenario.Condition != condition || seen[key] ||
			scenario.Status != "complete" ||
			scenario.ConfirmatoryBlocks < 1 {
			return fmt.Errorf("invalid sample-size scenario %s", key)
		}

		seen[key] = true
	}

	if len(seen) != len(workloads)*len(families) {
		return errors.New("CPU sample-size freeze is incomplete")
	}

	return nil
}

// CPUReadback represents a limit observed after admission. A nil limit is
// absent; it is distinct from a zero or invalid quantity.
type CPUReadback struct {
	Workload  string
	Condition string
	Limit     *string
}

// RenderCPULimits renders the frozen policy without consulting live state.
func RenderCPULimits(p CPUPolicies) ([]CPUReadback, map[string]CPUValues, error) {
	rendered := make(map[string]CPUValues, len(p.Policies))
	for _, policy := range p.Policies {
		if _, duplicate := rendered[policy.Workload]; duplicate {
			return nil, nil, fmt.Errorf("duplicate workload %q", policy.Workload)
		}

		rendered[policy.Workload] = CPUValues{FitMillicores: policy.FitMillicores, LowMillicores: policy.LowMillicores}
	}

	if err := ValidateCPUPolicies(p, rendered); err != nil {
		return nil, nil, err
	}

	result := make([]CPUReadback, 0, len(p.Policies)*3)
	for _, policy := range p.Policies {
		fit := fmt.Sprintf("%dm", policy.FitMillicores)
		low := fmt.Sprintf("%dm", policy.LowMillicores)
		result = append(
			result,
			CPUReadback{Workload: policy.Workload, Condition: fitLabel, Limit: &fit},
			CPUReadback{Workload: policy.Workload, Condition: valueLow, Limit: &low},
			CPUReadback{Workload: policy.Workload, Condition: modeUnlimited},
		)
	}

	return result, rendered, nil
}

// ValidateCPUAdmission checks both admission and subsequent readback before
// measurement against exactly the same frozen policy.
func ValidateCPUAdmission(p CPUPolicies, rendered map[string]CPUValues, admitted, readback []CPUReadback) error {
	if err := ValidateCPUReadbacks(p, rendered, admitted); err != nil {
		return fmt.Errorf("admission: %w", err)
	}

	if err := ValidateCPUReadbacks(p, rendered, readback); err != nil {
		return fmt.Errorf("readback: %w", err)
	}

	return nil
}

// ValidateCPUReadbacks compares the admitted workload limits with a frozen
// policy. Every workload must supply fit, low, and explicitly unlimited
// observations. It performs no cluster reads and does not qualify execution.
func ValidateCPUReadbacks(p CPUPolicies, rendered map[string]CPUValues, observations []CPUReadback) error {
	if err := ValidateCPUPolicies(p, rendered); err != nil {
		return err
	}

	seen := make(map[string]bool)

	for _, observation := range observations {
		values, ok := rendered[observation.Workload]
		if !ok {
			return fmt.Errorf("unknown workload %q", observation.Workload)
		}

		if err := recordCPUReadback(seen, observation, values); err != nil {
			return err
		}
	}

	for _, policy := range p.Policies {
		for _, condition := range []string{fitLabel, valueLow, modeUnlimited} {
			if !seen[policy.Workload+"/"+condition] {
				return fmt.Errorf("missing readback for %s/%s", policy.Workload, condition)
			}
		}
	}

	return nil
}

func recordCPUReadback(seen map[string]bool, observation CPUReadback, values CPUValues) error {
	key := observation.Workload + "/" + observation.Condition
	if seen[key] {
		return fmt.Errorf("duplicate readback %s", key)
	}

	seen[key] = true

	switch observation.Condition {
	case modeUnlimited:
		if observation.Limit != nil {
			return fmt.Errorf("unlimited CPU limit is present for %s", observation.Workload)
		}
	case fitLabel, valueLow:
		if observation.Limit == nil {
			return fmt.Errorf("missing CPU limit for %s", key)
		}

		quantity, err := resource.ParseQuantity(*observation.Limit)
		if err != nil || quantity.Sign() <= 0 {
			return fmt.Errorf("invalid CPU limit for %s", key)
		}

		want := values.FitMillicores
		if observation.Condition == valueLow {
			want = values.LowMillicores
		}

		expected := *resource.NewMilliQuantity(int64(want), resource.DecimalSI)
		if quantity.Cmp(expected) != 0 {
			return fmt.Errorf("CPU readback differs for %s", key)
		}
	default:
		return fmt.Errorf("unknown condition %q", observation.Condition)
	}

	return nil
}

// ValidateCPUPolicies checks that successful freezes cover each workload and
// are the values actually rendered. Admission must still verify provenance.
func ValidateCPUPolicies(p CPUPolicies, rendered map[string]CPUValues) error {
	if p.Protocol != cpuLimitsV1Label || p.Status != statusPASS {
		return errors.New("CPU policy freeze failed")
	}

	if len(rendered) != 4 {
		return errors.New("rendered policies do not match required workloads")
	}

	return validateRenderedCPUPolicies(p, rendered)
}

func validateRenderedCPUPolicies(p CPUPolicies, rendered map[string]CPUValues) error {
	required := map[string]bool{workloadCpuBound: false, valueIoBound: false, valueMemoryBound: false, modeHybrid: false}
	for _, v := range p.Policies {
		seen, ok := required[v.Workload]
		if invalidRenderedCPUPolicy(v, seen, ok) {
			return fmt.Errorf("invalid policy for %s", v.Workload)
		}

		got, ok := rendered[v.Workload]
		if !ok || got.FitMillicores != v.FitMillicores || got.LowMillicores != v.LowMillicores {
			return fmt.Errorf("rendered policy differs for %s", v.Workload)
		}

		required[v.Workload] = true
	}

	for name, ok := range required {
		if !ok {
			return fmt.Errorf("missing policy for %s", name)
		}
	}

	return nil
}

func invalidRenderedCPUPolicy(v CPUPolicy, seen, ok bool) bool {
	return !ok || seen || v.Status != statusPASS || v.FitMillicores <= 0 || v.LowMillicores <= 0 ||
		v.LowMillicores > v.FitMillicores ||
		len(v.Evidence) == 0
}
