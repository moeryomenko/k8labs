// Package catalog registers experiment families and available definitions.
package catalog

import "github.com/moeryomenko/k8labs/experiment/dsl"

func Families() []string {
	return []string{"kube-sched", "sched-core-modes", "sched-core-delta", "linux-sched", "cpu-limits"}
}

func Definitions() []dsl.Definition {
	return []dsl.Definition{
		{
			ID:       "kube-sched/capacity",
			Revision: 2,
			Family:   "kube-sched",
			Phases:   []string{"smoke"},
			Profiles: []string{"least-allocated", "most-allocated"},
			Claims:   []string{"lab", "workload-cluster", "control-plane-scheduler"},
			Metrics: []dsl.Metric{
				{
					Direction:  lowerLabel,
					Name:       "creation_to_scheduled_ms",
					Population: "bound-only",
					Precision:  "record-actual",
					Source:     "pod-condition",
					Unit:       "ms",
				},
				{Name: "placement_contract_met", Source: "burst-reducer", Unit: "bool"},
			},
			Workload: dsl.Workload{
				Excess:           3,
				Kind:             "capacity",
				RequestMCPU:      500,
				RequestMemoryMiB: 256,
				StabilityMS:      10000,
				TimeoutMS:        120000,
			},
			Requirements: dsl.Requirements{
				Access:            []string{"scheduler-profile", podWatchLabel},
				ControlPlane:      1,
				EligibleWorkers:   3,
				HomogeneousKernel: true,
				Scheduler:         modeEevdf,
				MemoryMiB:         4096,
				VCPUs:             2,
			},
		},
	}
}

// Cases lists the currently available smoke and preview entry points.
func Cases() []string { return Builtins().IDs() }
