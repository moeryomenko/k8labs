// Package scenarios contains immutable scheduling-study catalogs and models.
package scenarios

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

//go:embed modes.json
var modesJSON []byte

type ModeGroup struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Parent   string `json:"parent"`
	Weight   int    `json:"weight"`
	Threads  int    `json:"threads"`
	CPUMax   string `json:"cpu_max"`
	Workload string `json:"workload"`
	Subtree  bool   `json:"subtree"`
}

func ModeNames() []string { return []string{"up", valueSmp, modeConcur, valueMax, tasksLabel} }
func ModeScenarioNames() []string {
	return []string{"weighted_threads", "qos_nested", modeQuota, "latency"}
}

func ModeSummaries() map[string]string {
	return map[string]string{
		"up":       "full group weight on every CPU (F_g_n = 1)",
		valueSmp:   "group weight distributed across the CPUs its tasks use",
		modeConcur: "min(tasks, cpus) x weight (per active CPU)",
		valueMax:   "cpus x weight, clipped at nice -20",
		tasksLabel: "tasks x weight (weight per runnable task)",
	}
}

// ModeGroups returns a fresh copy of the complete direct and nested groups.
func ModeGroups(name string) ([]ModeGroup, error) {
	var all map[string][]ModeGroup
	if err := json.Unmarshal(modesJSON, &all); err != nil {
		return nil, err
	}

	groups, ok := all[name]
	if !ok {
		return nil, fmt.Errorf("unknown scenario %q", name)
	}

	return groups, nil
}

// ModeMultiplier is the historical idealized full-concurrency weight model.
func ModeMultiplier(mode string, threads, cpus int) (int, error) {
	if threads < 1 || threads > 1<<20 || cpus < 1 || cpus > 1<<20 {
		return 0, errors.New("invalid thread or CPU count")
	}

	switch mode {
	case "up", valueSmp:
		return 1, nil
	case modeConcur:
		return min(threads, cpus), nil
	case valueMax:
		return cpus, nil
	case tasksLabel:
		return threads, nil
	default:
		return 0, errors.New("unknown mode")
	}
}

// ExpectedShares returns nil for quota, where the cap determines the split.
// Nested QoS shares describe parent groups; callers must not treat this ideal
// model as a measurement or verdict.
func ExpectedShares(scenario, mode string, cpus int) (map[string]float64, error) {
	groups, err := ModeGroups(scenario)
	if err != nil {
		return nil, err
	}

	if _, err = ModeMultiplier(mode, 1, cpus); err != nil {
		return nil, err
	}

	if scenario == modeQuota {
		return nil, nil
	}

	weights := map[string]float64{}
	total := 0.0

	for _, g := range groups {
		if g.Kind == "child" {
			continue
		}

		mult, e := ModeMultiplier(mode, g.Threads, cpus)
		if e != nil {
			return nil, e
		}

		v := float64(g.Weight * mult)
		weights[g.Name] = v
		total += v
	}

	if total <= 0 {
		return nil, errors.New("empty modeled weight")
	}

	for k, v := range weights {
		weights[k] = v / total
	}

	return weights, nil
}

// ParseActiveMode accepts exactly one parenthesized supported mode.
func ParseActiveMode(text string) (string, error) {
	active := ""

	for _, part := range strings.Fields(text) {
		if strings.HasPrefix(part, "(") && strings.HasSuffix(part, ")") {
			if active != "" {
				return "", errors.New("multiple active modes")
			}

			active = strings.TrimSuffix(strings.TrimPrefix(part, "("), ")")
		}
	}

	if active == "" {
		return "", errors.New("missing active mode")
	}

	if _, err := ModeMultiplier(active, 1, 1); err != nil {
		return "", err
	}

	return active, nil
}
