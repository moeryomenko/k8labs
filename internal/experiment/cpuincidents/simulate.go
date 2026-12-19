package cpuincidents

import (
	"errors"
	"math"
	"reflect"
)

type Assumptions struct {
	UnlimitedCapacityRPS float64 `json:"unlimited_capacity_rps"`
	LimitedCapacityRPS   float64 `json:"limited_capacity_rps"`
	ReplicaCapacityRPS   float64 `json:"replica_capacity_rps"`
	RecoverySeconds      float64 `json:"recovery_seconds"`
	HPAReplicas          []int   `json:"hpa_replicas"`
}
type SimulatedWindow struct {
	Phase            string  `json:"phase"`
	OfferedRPS       int     `json:"offered_rps"`
	DurationSeconds  int     `json:"duration_seconds"`
	MeanCapacityRPS  float64 `json:"assumed_mean_capacity_rps"`
	ServedRequests   float64 `json:"estimated_served_requests"`
	UnservedRequests float64 `json:"estimated_unserved_requests"`
}
type SimulatedArm struct {
	Name    string            `json:"name"`
	Windows []SimulatedWindow `json:"windows"`
}
type SimulatedScenario struct {
	Name string         `json:"name"`
	Arms []SimulatedArm `json:"arms"`
}
type Simulation struct {
	Format      string              `json:"format"`
	Synthetic   bool                `json:"synthetic"`
	Scope       string              `json:"scope"`
	Assumptions Assumptions         `json:"assumptions"`
	Scenarios   []SimulatedScenario `json:"scenarios"`
}

// Simulate is a deterministic capacity-only illustration. It does not model
// queueing, retries, latency, scheduling, HPA control, or observed recovery.
func Simulate(plan Plan, a Assumptions) (Simulation, error) {
	if err := validateSimulationInputs(plan, a); err != nil {
		return Simulation{}, err
	}
	out := Simulation{
		Format:      "k8labs.cpu-incident-simulation/v1",
		Synthetic:   true,
		Scope:       "capacity-only synthetic illustration; not measurements or an HPA prediction",
		Assumptions: a,
	}
	for _, scenario := range plan.Scenarios {
		item := SimulatedScenario{Name: scenario.Name}
		arms := scenario.Arms
		if len(arms) == 0 {
			arms = []string{serviceLabel}
		}
		for _, arm := range arms {
			result := SimulatedArm{Name: arm}
			elapsedAfterEvent := 0.0
			for i, w := range scenario.Windows {
				capacity := 0.0
				served := -1.0
				switch arm {
				case modeUnlimited:
					capacity = a.UnlimitedCapacityRPS
				case modeLimited:
					capacity = a.LimitedCapacityRPS
				case hpaLabel:
					if len(a.HPAReplicas) != len(scenario.Windows) || a.HPAReplicas[i] < 1 || a.HPAReplicas[i] > 6 {
						return Simulation{}, errors.New("explicit HPA replica count 1..6 required for every ramp window")
					}
					capacity = float64(a.HPAReplicas[i]) * a.ReplicaCapacityRPS
				case serviceLabel:
					capacity = 3 * a.ReplicaCapacityRPS
					if w.Phase != baselineLabel {
						remaining := math.Max(0, math.Min(float64(w.DurationSeconds), a.RecoverySeconds-elapsedAfterEvent))
						available := 2.0
						if scenario.Name == commandDrain && scenario.PDBMinimum == nil {
							available = 0
						}
						if scenario.Name == commandDrain && scenario.PDBMinimum != nil {
							available = float64(*scenario.PDBMinimum)
						}
						capacity = (remaining*available + (float64(w.DurationSeconds)-remaining)*3) / float64(
							w.DurationSeconds,
						) * a.ReplicaCapacityRPS
						served = remaining*math.Min(
							float64(w.Rate),
							available*a.ReplicaCapacityRPS,
						) + (float64(w.DurationSeconds)-remaining)*math.Min(
							float64(w.Rate),
							3*a.ReplicaCapacityRPS,
						)
						elapsedAfterEvent += float64(w.DurationSeconds)
					}
				default:
					return Simulation{}, errors.New("unknown simulation arm")
				}
				if served < 0 {
					served = math.Min(float64(w.Rate), capacity) * float64(w.DurationSeconds)
				}
				offered := float64(w.Rate * w.DurationSeconds)
				result.Windows = append(
					result.Windows,
					SimulatedWindow{w.Phase, w.Rate, w.DurationSeconds, capacity, served, offered - served},
				)
			}
			item.Arms = append(item.Arms, result)
		}
		out.Scenarios = append(out.Scenarios, item)
	}
	return out, nil
}

func validateSimulationInputs(plan Plan, a Assumptions) error {
	if err := validateIncidentPlan(plan); err != nil {
		return err
	}
	for _, v := range []float64{a.UnlimitedCapacityRPS, a.LimitedCapacityRPS, a.ReplicaCapacityRPS, a.RecoverySeconds} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1e7 {
			return errors.New("explicit positive bounded assumptions required")
		}
	}
	return nil
}

func validateIncidentPlan(plan Plan) error {
	if plan.Format != "k8labs.cpu-incident-plan/v1" || len(plan.Scenarios) == 0 {
		return errors.New("invalid plan")
	}
	var names []string
	pdb := false
	for _, scenario := range plan.Scenarios {
		names = append(names, scenario.Name)
		if scenario.Name == commandDrain && scenario.PDBMinimum != nil {
			pdb = true
		}
	}
	canonical, err := BuildPlan(names, pdb)
	if err != nil || !reflect.DeepEqual(plan, canonical) {
		return errors.New("invalid or modified incident plan")
	}
	return nil
}
