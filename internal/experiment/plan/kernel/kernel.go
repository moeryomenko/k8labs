// Package kernel builds non-executable previews for kernel scheduling studies.
package kernel

import (
	"crypto/sha256"
	"fmt"
	"sort"
)

type Group struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Parent     string `json:"parent,omitempty"`
	Subtree    bool   `json:"subtree,omitempty"`
	Threads    int    `json:"threads,omitempty"`
	Weight     int    `json:"weight"`
	CPUMax     string `json:"cpu_max,omitempty"`
	Workload   string `json:"workload"`
	IntervalUS int    `json:"interval_us,omitempty"`
	PeriodUS   int    `json:"period_us,omitempty"`
	BurnUS     int    `json:"burn_us,omitempty"`
	Rate       int    `json:"rate,omitempty"`
}
type Cell struct {
	ID       string  `json:"id"`
	Arm      string  `json:"arm"`
	Scenario string  `json:"scenario"`
	Groups   []Group `json:"groups"`
}
type Block struct {
	ID    string `json:"id"`
	Cells []Cell `json:"cells"`
}
type CostEstimate struct {
	Cells      int    `json:"cells"`
	DurationMS *int64 `json:"duration_ms"`
}
type Preview struct {
	Phase      string            `json:"phase"`
	Seed       int64             `json:"seed"`
	Exclusions []string          `json:"exclusions"`
	Units      map[string]string `json:"units"`
	Claims     []string          `json:"claims"`
	Cost       CostEstimate      `json:"cost"`
	Format     string            `json:"format"`
	Case       string            `json:"case"`
	Ordering   string            `json:"ordering"`
	Executable bool              `json:"executable"`
	Blocks     []Block           `json:"blocks"`
	Unresolved []string          `json:"unresolved"`
}

func ordered(values []string, seed int64, block int, namespace string) []string {
	out := append([]string(nil), values...)
	sort.Slice(out, func(i, j int) bool {
		a := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%s", namespace, seed, block, out[i])))
		b := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%s", namespace, seed, block, out[j])))

		return string(a[:]) < string(b[:])
	})

	return out
}

func preview(
	caseID string,
	arms, scenarios []string,
	groups map[string][]Group,
	repetitions int,
	seed int64,
	alternate bool,
) (Preview, error) {
	if repetitions < 1 || repetitions > 100000 {
		return Preview{}, fmt.Errorf("invalid repetitions")
	}

	p := Preview{
		Phase:      "preview",
		Seed:       seed,
		Exclusions: []string{"incomplete blocks", "synthetic evidence from confirmatory analysis"},
		Units:      map[string]string{"usage": "microseconds", "interval": "microseconds", "duration": "milliseconds"},
		Format:     "k8labs.kernel-preview/v1",
		Case:       caseID,
		Claims:     []string{"lab", "worker-scheduler", "worker-cgroups"},
		Cost:       CostEstimate{Cells: repetitions * len(arms) * len(scenarios)},
		Ordering:   "sha256-order/v1",
		Executable: false,
		Unresolved: []string{
			"verified host and baseline",
			"frozen workload and timing inputs",
			"cleanup and observer binding",
		},
	}
	if caseID == "sched-core-delta/steal" {
		p.Claims = append(p.Claims, "host-affinity", "host-governor")
	}

	for i := range repetitions {
		b := Block{ID: fmt.Sprintf("b%03d", i+1)}

		armOrder := ordered(arms, seed, i, caseID)
		if alternate && i%2 == 0 {
			armOrder = append([]string(nil), arms...)
		} else if alternate {
			armOrder = []string{arms[1], arms[0]}
		}

		for _, arm := range armOrder {
			for _, scenario := range scenarios {
				id := fmt.Sprintf("%s-p%02d", b.ID, len(b.Cells)+1)
				b.Cells = append(
					b.Cells,
					Cell{ID: id, Arm: arm, Scenario: scenario, Groups: append([]Group(nil), groups[scenario]...)},
				)
			}
		}

		p.Blocks = append(p.Blocks, b)
	}

	return p, nil
}

func Modes(repetitions int, seed int64) (Preview, error) {
	groups := map[string][]Group{
		"weighted_threads": {
			{Name: "w400-t1", Kind: groupKind, Threads: 1, Weight: 400, Workload: workloadCPU},
			{Name: "w200-t2", Kind: groupKind, Threads: 2, Weight: 200, Workload: workloadCPU},
			{Name: "w100-t4", Kind: groupKind, Threads: 4, Weight: 100, Workload: workloadCPU},
		},
		modeQuota: {
			{Name: "limited", Kind: groupKind, Threads: 2, Weight: 100, CPUMax: "50000 100000", Workload: workloadCPU},
			{Name: "open", Kind: groupKind, Threads: 2, Weight: 100, Workload: workloadCPU},
		},
		latencyWorkload: {
			{Name: "load", Kind: groupKind, Threads: 2, Weight: 400, Workload: workloadCPU},
			{Name: "probe", Kind: groupKind, Threads: 1, Weight: 100, Workload: latencyWorkload},
		},
		"qos_nested": {
			{Name: "qos-guaranteed", Kind: "parent", Threads: 1, Weight: 100, Workload: workloadCPU},
			{Name: qosBurstableLabel, Kind: "parent", Subtree: true, Threads: 4, Weight: 100, Workload: "none"},
			{
				Name:     "qos-burstable-pod-a",
				Kind:     "child",
				Parent:   qosBurstableLabel,
				Threads:  2,
				Weight:   100,
				Workload: workloadCPU,
			},
			{
				Name:     "qos-burstable-pod-b",
				Kind:     "child",
				Parent:   qosBurstableLabel,
				Threads:  2,
				Weight:   100,
				Workload: workloadCPU,
			},
		},
	}

	return preview(
		"sched-core-modes/matrix",
		[]string{"up", "smp", "concur", "max", "tasks"},
		[]string{"weighted_threads", modeQuota, latencyWorkload, "qos_nested"},
		groups,
		repetitions,
		seed,
		false,
	)
}

func Delta(repetitions int, seed int64) (Preview, error) {
	load := Group{Name: "load", Kind: groupKind, Threads: 2, Weight: 400, Workload: workloadCPU}
	groups := map[string][]Group{
		"slice": {
			load,
			{Name: "burst", Kind: groupKind, Weight: 100, Workload: "periodic", Threads: 1, BurnUS: 500, PeriodUS: 5000},
		},
		"fairness": {
			load,
			{Name: "fair", Kind: groupKind, Weight: 100, Workload: "periodic", Threads: 4, BurnUS: 200, PeriodUS: 2000},
		},
		workloadWakeup: {load, {Name: "probe", Kind: groupKind, Weight: 100, Workload: workloadWakeup, IntervalUS: 1000}},
		workloadChurn: {
			load,
			{Name: workloadChurn, Kind: groupKind, Weight: 100, Workload: workloadChurn, Rate: 200, BurnUS: 20},
		},
		modeQuota: {
			{
				Name:       "limited",
				Kind:       groupKind,
				Weight:     100,
				Workload:   "cpu+wakeup",
				Threads:    2,
				IntervalUS: 1000,
				CPUMax:     "50000 100000",
			},
			{Name: "open", Kind: groupKind, Weight: 100, Workload: workloadCPU, Threads: 2},
		},
	}

	return preview(
		"sched-core-delta/kernel",
		[]string{"stock", "custom"},
		[]string{"slice", "fairness", workloadWakeup, workloadChurn, modeQuota},
		groups,
		repetitions,
		seed,
		true,
	)
}

func Steal(repetitions int, seed int64) (Preview, error) {
	groups := map[string][]Group{
		"steal": {
			{Name: "pair", Kind: groupKind, Weight: 400, Workload: "pingpong", BurnUS: 20},
			{Name: "burn", Kind: groupKind, Weight: 100, Workload: workloadCPU, Threads: 2},
		},
	}

	return preview(
		"sched-core-delta/steal",
		[]string{"custom-nogov", "custom-gov"},
		[]string{"steal"},
		groups,
		repetitions,
		seed,
		true,
	)
}
