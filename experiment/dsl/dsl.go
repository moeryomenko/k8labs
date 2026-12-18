// Package dsl defines experiment metadata and placement protocol inputs.
package dsl

type Definition struct {
	ID           string
	Revision     int
	Family       string
	Phases       []string
	Profiles     []string
	Claims       []string
	Metrics      []Metric
	Workload     Workload
	Requirements Requirements
}
type Metric struct {
	Direction  string `json:"direction,omitempty"`
	Name       string `json:"name"`
	Population string `json:"population,omitempty"`
	Precision  string `json:"precision,omitempty"`
	Source     string `json:"source"`
	Unit       string `json:"unit"`
}
type Workload struct {
	Excess           int    `json:"excess"`
	Kind             string `json:"kind"`
	RequestMCPU      int    `json:"request_mcpu"`
	RequestMemoryMiB int    `json:"request_memory_mib"`
	StabilityMS      int    `json:"stability_ms"`
	TimeoutMS        int    `json:"timeout_ms"`
}
type Requirements struct {
	Access            []string `json:"access"`
	ControlPlane      int      `json:"control_plane"`
	EligibleWorkers   int      `json:"eligible_workers"`
	HomogeneousKernel bool     `json:"require_homogeneous_kernel"`
	Scheduler         string   `json:"scheduler"`
	MemoryMiB         int      `json:"worker_memory_mib"`
	VCPUs             int      `json:"worker_vcpus"`
}

// Factor declares the ordered values of one dimension of a protocol.
type Factor struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// FrozenInput names a value that must be resolved and frozen before execution.
type FrozenInput struct {
	Name     string `json:"name"`
	Unit     string `json:"unit"`
	Required bool   `json:"required"`
}
type Window struct {
	Name        string `json:"name"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
	FrozenInput string `json:"frozen_input,omitempty"`
}
type Observer struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}
type EvidenceRequirement struct {
	Name     string `json:"name"`
	Observer string `json:"observer"`
}
type Estimator struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Unit    string `json:"unit"`
}
type ReplacementRule struct {
	Allowed bool   `json:"allowed"`
	Unit    string `json:"unit"`
}

// Protocol describes data and operations without embedding executable code.
type Protocol struct {
	ID               string                `json:"id"`
	Kind             string                `json:"kind"`
	Placement        *Definition           `json:"placement,omitempty"`
	Prerequisites    []string              `json:"prerequisites,omitempty"`
	FrozenInputs     []FrozenInput         `json:"frozen_inputs,omitempty"`
	WorkloadKind     string                `json:"workload_kind,omitempty"`
	Windows          []Window              `json:"windows,omitempty"`
	Observers        []Observer            `json:"observers,omitempty"`
	RequiredEvidence []EvidenceRequirement `json:"required_evidence,omitempty"`
	Outcomes         []Metric              `json:"outcomes,omitempty"`
	Estimators       []Estimator           `json:"estimators,omitempty"`
	Replacement      ReplacementRule       `json:"replacement"`
	Revision         int                   `json:"revision"`
	Factors          []Factor              `json:"factors"`
	Claims           []string              `json:"claims"`
	Metric           Metric                `json:"metric"`
}
