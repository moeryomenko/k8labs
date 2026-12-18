package syntheticgen

import (
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/kernel"
)

func sampleCells(r *Random) []cpulimits.Cell {
	pool := cpulimits.Cells()
	out := make([]cpulimits.Cell, len(pool))
	for i := range out {
		j := r.below(len(pool) - i)
		out[i] = pool[j]
		pool[j] = pool[len(pool)-i-1]
	}
	return out
}

// LegacyCPUSchedule returns complete historical non-executable block orders.
func LegacyCPUSchedule(blocks int, seed int64) ([][]cpulimits.Cell, error) {
	if blocks < 1 || blocks > 10000 {
		return nil, fmt.Errorf("invalid block count")
	}
	magnitude := uint64(seed)
	if seed < 0 {
		magnitude = uint64(-(seed + 1)) + 1
	}
	rng := New64(magnitude)
	out := make([][]cpulimits.Cell, blocks)
	for i := range out {
		out[i] = sampleCells(rng)
	}
	return out, nil
}
func shuffled(values []string, seed uint32) []string {
	v := append([]string(nil), values...)
	New(seed).Shuffle(len(v), func(i, j int) { v[i], v[j] = v[j], v[i] })
	return v
}

// LegacyPlans produces historical preview shapes only; none authorize runs.
func LegacyPlans() (map[string]any, error) {
	out := map[string]any{}
	const base = 20261015
	profiles := []string{"least-allocated", "most-allocated", "topology-spread"}
	blocks := []any{}
	for b := 1; b <= 5; b++ {
		order := shuffled(profiles, base+uint32(b))
		result := []string{"least-allocated"}
		for _, p := range order {
			if p != "least-allocated" {
				result = append(result, p)
			}
		}
		blocks = append(blocks, map[string]any{"block": b, "printed_seed": base + b, "order": result})
	}
	out["kube-sched.json"] = map[string]any{"base_seed": base, "blocks": blocks}
	arms := shuffled(linuxSchedulers, base)
	blocks = []any{}
	for b := 1; b <= 5; b++ {
		order := append(append([]string{}, arms[b-1:]...), arms[:b-1]...)
		blocks = append(blocks, map[string]any{"block": b, "printed_seed": base + b, "order": order})
	}
	out["linux-sched.json"] = map[string]any{"base_seed": base, "scenario": "http", "legacy_preview_only": true, "blocks": blocks}
	rng := New(20261024)
	blocks = []any{}
	for b := 1; b <= 2; b++ {
		blocks = append(blocks, map[string]any{"block": b, "cells": sampleCells(rng)})
	}
	out["cpu-limits.json"] = map[string]any{"seed": 20261024, "blocks": blocks}
	factors := []struct {
		name   string
		levels []int
	}{{"cpu_millis", []int{250, 500, 1000}}, {"replicas", []int{1, 2}}, {"load_rps", []int{50, 100}}}
	cells := []map[string]int{{}}
	ordered := []any{}
	for _, factor := range factors {
		ordered = append(ordered, []any{factor.name, factor.levels})
		next := []map[string]int{}
		for _, prior := range cells {
			for _, level := range factor.levels {
				copy := map[string]int{}
				for k, v := range prior {
					copy[k] = v
				}
				copy[factor.name] = level
				next = append(next, copy)
			}
		}
		cells = next
	}
	baseline := cells[0]
	rest := append([]map[string]int(nil), cells[1:]...)
	New(17).Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	chosen := append([]map[string]int(nil), rest[:3]...)
	New(17).Shuffle(len(chosen), func(i, j int) { chosen[i], chosen[j] = chosen[j], chosen[i] })
	chosen = append([]map[string]int{baseline}, chosen...)
	frac := map[string]any{"cells": chosen, "design": "fractional", "full_cells": 12, "planned_cells": 4, "preview": map[string]any{"estimated_cpu_millicore_seconds": 2400000, "estimated_seconds": 4800, "full_trials": 24, "planned_trials": 8}, "repetitions": 2, "seed": 17, "total_trials": 8}
	out["cpu-limits-phase8.json"] = map[string]any{"ordered_factors": ordered, "budget_cap": 8, "default_exit": 2, "fractional": frac}
	for _, family := range []string{"modes", "delta", "delta-steal"} {
		var p kernel.Preview
		var err error
		switch family {
		case "modes":
			p, err = kernel.Modes(1, 20261024)
		case "delta":
			p, err = kernel.Delta(1, 20261024)
		default:
			p, err = kernel.Steal(1, 20261024)
		}
		if err != nil {
			return nil, err
		}
		scenarios := map[string]any{}
		scenarioNames := []string{}
		for _, cell := range p.Blocks[0].Cells {
			if _, seen := scenarios[cell.Scenario]; seen {
				continue
			}
			scenarioNames = append(scenarioNames, cell.Scenario)
			groups := make([]any, 0, len(cell.Groups))
			for _, g := range cell.Groups {
				if family == "modes" {
					groups = append(groups, map[string]any{"name": g.Name, "kind": g.Kind, "parent": g.Parent, "subtree": g.Subtree, "threads": g.Threads, "weight": g.Weight, "workload": g.Workload, "cpu_max": g.CPUMax})
				} else {
					workloads := []any{}
					switch g.Workload {
					case "cpu":
						workloads = append(workloads, map[string]any{"kind": "cpu", "threads": g.Threads})
					case "periodic":
						workloads = append(workloads, map[string]any{"kind": "periodic", "threads": g.Threads, "burn_us": g.BurnUS, "period_us": g.PeriodUS})
					case "wakeup":
						workloads = append(workloads, map[string]any{"kind": "wakeup", "interval_us": g.IntervalUS})
					case "churn":
						workloads = append(workloads, map[string]any{"kind": "churn", "rate": g.Rate, "work_us": g.BurnUS})
					case "pingpong":
						workloads = append(workloads, map[string]any{"kind": "pingpong", "burn_us": g.BurnUS})
					case "cpu+wakeup":
						workloads = append(workloads, map[string]any{"kind": "cpu", "threads": g.Threads}, map[string]any{"kind": "wakeup", "interval_us": g.IntervalUS})
					default:
						return nil, fmt.Errorf("unknown legacy workload %s", g.Workload)
					}
					groups = append(groups, map[string]any{"name": g.Name, "weight": g.Weight, "cpu_max": g.CPUMax, "workloads": workloads})
				}
			}
			scenarios[cell.Scenario] = groups
		}
		if family == "delta" {
			scenarioNames = []string{"wakeup", "slice", "fairness", "quota", "churn"}
		}
		plan := map[string]any{"run_id": "fixture", "reps": []any{}, "scenarios": scenarios, "duration_s": 8.0, "warmup_s": 2.0}
		reps := []any{}
		if family == "modes" {
			modes := []string{"up", "smp", "concur", "max", "tasks"}
			plan["modes"] = modes
			plan["cooldown_s"] = 1.0
			for rep := 1; rep <= 3; rep++ {
				reps = append(reps, map[string]any{"rep": rep, "mode_order": shuffled(modes, 20261024+uint32(rep))})
			}
		} else {
			plan["arm"] = "custom"
			if family == "delta-steal" {
				plan["arm"] = "custom-gov"
			}
			plan["block"] = "01"
			plan["cooldown_s"] = 0.5
			plan["parent_weight"] = 10000
			for rep := 1; rep <= 3; rep++ {
				reps = append(reps, map[string]any{"rep": rep, "scenario_order": shuffled(scenarioNames, 20261024+uint32(rep))})
			}
		}
		plan["reps"] = reps
		out["sched-core-"+family+".json"] = map[string]any{"base_seed": 20261024, "plan": plan}
	}
	return out, nil
}
