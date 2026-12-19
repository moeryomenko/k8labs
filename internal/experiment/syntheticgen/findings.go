package syntheticgen

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

// Findings reproduces two synthetic historical cases. It invokes only the
// in-memory placement reducer and admission guard; it never contacts a cluster.
func Findings(ctx context.Context) (map[string]any, error) {
	policyStatus := "FAIL"

	sample := freeze.CPUSize{}
	if freeze.ValidateCPUSize(sample) == nil {
		return nil, fmt.Errorf("empty sample-size unexpectedly accepted")
	}

	if freeze.ValidateCPUPolicies(freeze.CPUPolicies{Status: policyStatus}, nil) == nil {
		return nil, fmt.Errorf("failed policy unexpectedly accepted")
	}

	freezeCase := map[string]any{
		"inputs":               map[string]any{"policies_status": policyStatus, "sample_size": map[string]any{}},
		"legacy_freeze_exit":   1,
		"legacy_dry_run_exit":  0,
		"legacy_planned_cells": len(cpulimits.Cells()),
		"required_go_behavior": "Reject the run before any side effects",
	}

	workers := []any{}
	for _, name := range []string{"w1", "w2", "w3"} {
		workers = append(
			workers,
			map[string]any{
				"metadata":    map[string]any{nameKey: name, "labels": map[string]any{}},
				commandStatus: map[string]any{"allocatable": map[string]string{fieldCpu: "2", "memory": "4Gi"}},
			},
		)
	}

	return simulateFindings(ctx, freezeCase, workers)
}

func simulateFindings(ctx context.Context, freezeCase map[string]any, workers []any) (map[string]any, error) {
	fit := len(workers) * 2000 / 500
	names := make([]string, fit+3)
	observed := make([]any, len(names))
	missing := []string{}

	for i := range names {
		name := fmt.Sprintf("sched-probe-b1-%d", i)
		names[i] = name
		bound := i < fit
		spec := map[string]any{}
		phase, status, reason := "Pending", "False", "Unschedulable"

		if bound {
			spec["nodeName"] = fmt.Sprintf("w%d", i%len(workers)+1)
			phase, status, reason = "Running", "True", "Scheduled"
		} else {
			missing = append(missing, "'"+name+"'")
		}

		observed[i] = map[string]any{
			"metadata": map[string]any{
				nameKey:             name,
				"uid":               fmt.Sprintf("uid-%d", i),
				"creationTimestamp": "2026-01-01T00:00:00Z",
			},
			"spec": spec,
			commandStatus: map[string]any{
				fieldPhase: phase,
				"conditions": []any{
					map[string]any{
						"type":               "PodScheduled",
						commandStatus:        status,
						"reason":             reason,
						"lastTransitionTime": "2026-01-01T00:00:02Z",
					},
				},
			},
		}
	}

	start, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	end, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:02Z")
	latency := end.Sub(start)

	legacyRows := make([][]string, 0, 3)
	for _, name := range names[:3] {
		legacyRows = append(
			legacyRows,
			[]string{"1", policyTopologySpread, name, fmt.Sprintf("%.3f", latency.Seconds()), "0", "1"},
		)
	}

	result := map[string]any{
		modeSynthetic:    true,
		"workers":        workers,
		"existing_usage": map[string]any{},
		"capacity": map[string]any{
			"matrix":         policyLeastAllocated,
			"submitted":      names,
			"observed":       observed,
			"legacy_outcome": "placement burst unresolved; Pods not scheduled within 0s: [" + strings.Join(missing, ", ") + "]",
			"legacy_rows":    0,
			"go_expectation_after_verified_stability": map[string]any{"bound": fit, "unschedulable": len(names) - fit},
		},
		"clock": map[string]any{
			"matrix":              policyTopologySpread,
			"submitted":           names[:3],
			"observed":            observed[:3],
			"client_unix_seconds": start.Unix(),
			"legacy_rows":         legacyRows,
			"expected_ms":         latency.Milliseconds(),
		},
	}

	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}

	replayed, err := placement.Replay(ctx, data)
	if err != nil {
		return nil, err
	}

	if replayed.Bound != fit || replayed.Rejected != len(names)-fit || !replayed.Simulated {
		return nil, fmt.Errorf("synthetic placement replay mismatch")
	}

	return map[string]any{"freeze.json": freezeCase, "placement.json": result}, nil
}
