package scenarios

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed delta.json
var deltaJSON []byte

//go:embed delta-metrics.json
var deltaMetricsJSON []byte

type DeltaWorkload struct {
	Kind       string `json:"kind"`
	Threads    int    `json:"threads,omitempty"`
	IntervalUS int    `json:"interval_us,omitempty"`
	PeriodUS   int    `json:"period_us,omitempty"`
	BurnUS     int    `json:"burn_us,omitempty"`
	Rate       int    `json:"rate,omitempty"`
	WorkUS     int    `json:"work_us,omitempty"`
}
type DeltaGroup struct {
	Name      string          `json:"name"`
	Weight    int             `json:"weight"`
	CPUMax    string          `json:"cpu_max"`
	Workloads []DeltaWorkload `json:"workloads"`
}
type DeltaMetric struct {
	Scenario  string `json:"scenario"`
	Group     string `json:"group"`
	Metric    string `json:"metric"`
	Direction string `json:"direction"`
	Expected  string `json:"expected,omitempty"`
	Contrast  string `json:"contrast,omitempty"`
	Feature   string `json:"feature"`
	Rationale string `json:"rationale"`
}

func DeltaScenarioNames() []string {
	return []string{"wakeup", "slice", "fairness", modeQuota, "churn", stealLabel}
}

func DeltaDefaultScenarios() []string {
	return []string{"wakeup", "slice", "fairness", modeQuota, "churn"}
}
func DeltaArms() []string { return []string{"stock", "custom", "custom-nogov", "custom-gov"} }
func DeltaGroups(name string) ([]DeltaGroup, error) {
	var all map[string][]DeltaGroup
	if err := json.Unmarshal(deltaJSON, &all); err != nil {
		return nil, err
	}

	groups, ok := all[name]
	if !ok {
		return nil, fmt.Errorf("unknown scenario %q", name)
	}

	return groups, nil
}

func DeltaMetrics() ([]DeltaMetric, error) {
	var specs []DeltaMetric
	if err := json.Unmarshal(deltaMetricsJSON, &specs); err != nil {
		return nil, err
	}

	return specs, nil
}

func DeltaContrast(name string) (controlPolicy, treatmentPolicy string, resultErr error) {
	if _, err := DeltaGroups(name); err != nil {
		return "", "", err
	}

	if name == stealLabel {
		return "custom-nogov", "custom-gov", nil
	}

	return "stock", "custom", nil
}
