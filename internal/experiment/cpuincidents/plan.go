// Package cpuincidents describes and analyzes offline Phase 7.7 incidents.
package cpuincidents

import (
	"errors"
	"fmt"
)

type Window struct {
	Phase           string `json:"phase"`
	Rate            int    `json:"offered_rps"`
	DurationSeconds int    `json:"duration_seconds"`
}
type Scenario struct {
	Name       string   `json:"name"`
	Arms       []string `json:"arms"`
	Windows    []Window `json:"windows"`
	Replicas   int      `json:"replicas,omitempty"`
	PDBMinimum *int     `json:"pdb_min_available,omitempty"`
	HPA        *HPA     `json:"hpa,omitempty"`
}
type HPA struct {
	MinReplicas   int    `json:"min_replicas"`
	MaxReplicas   int    `json:"max_replicas"`
	TargetPercent int    `json:"target_utilization_pct"`
	Request       string `json:"cpu_request"`
	Limit         string `json:"cpu_limit"`
}
type Plan struct {
	Format    string     `json:"format"`
	Scope     string     `json:"scope"`
	Request   string     `json:"cpu_request"`
	Limited   string     `json:"limited_cpu"`
	Unlimited *string    `json:"unlimited_cpu"`
	Scenarios []Scenario `json:"scenarios"`
}

func BuildPlan(names []string, pdb bool) (Plan, error) {
	if len(names) == 0 {
		return Plan{}, errors.New("at least one scenario required")
	}

	p := Plan{
		Format:  "k8labs.cpu-incident-plan/v1",
		Scope:   "offline preview; live operations are not qualified",
		Request: "100m",
		Limited: "120m",
	}
	seen := map[string]bool{}
	ramp := []Window{
		{rampLabel, 300, 6},
		{rampLabel, 600, 6},
		{rampLabel, 900, 6},
		{rampLabel, 1200, 8},
		{rampLabel, 1600, 8},
		{rampLabel, 2200, 8},
		{rampLabel, 3000, 8},
	}

	for _, name := range names {
		if seen[name] {
			return Plan{}, fmt.Errorf("duplicate scenario %q", name)
		}

		seen[name] = true

		var s Scenario

		switch name {
		case spikeLabel:
			s = Scenario{
				Name:    name,
				Arms:    []string{modeUnlimited, modeLimited},
				Windows: []Window{{baselineLabel, 800, 8}, {spikeLabel, 3000, 15}, {"recovery", 800, 10}},
			}
		case rampLabel:
			s = Scenario{
				Name:    name,
				Arms:    []string{modeUnlimited, modeLimited, hpaLabel},
				Windows: append([]Window(nil), ramp...),
				HPA:     &HPA{1, 6, 60, "100m", "120m"},
			}
		case evictionLabel:
			s = Scenario{
				Name:     name,
				Replicas: 3,
				Windows:  []Window{{baselineLabel, 1000, 10}, {valueOutage, 1000, 15}, {"recovery", 1000, 20}},
			}
		case commandDrain:
			s = Scenario{Name: name, Replicas: 3, Windows: []Window{{baselineLabel, 1000, 10}, {"during-recovery", 1000, 25}}}

			if pdb {
				v := 2
				s.PDBMinimum = &v
			}
		default:
			return Plan{}, fmt.Errorf("unknown scenario %q", name)
		}

		p.Scenarios = append(p.Scenarios, s)
	}

	return p, nil
}
