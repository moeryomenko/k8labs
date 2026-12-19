// Package plan compiles offline experiment designs.
package plan

import (
	"encoding/json"
	"fmt"

	"github.com/moeryomenko/k8labs/experiment/dsl"
	"github.com/moeryomenko/k8labs/experiments/catalog"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/kernel"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type Cell struct {
	ID      string `json:"id"`
	Profile string `json:"profile"`
}
type Block struct {
	ID           string `json:"id"`
	OrderedCells []Cell `json:"ordered_cells"`
}

func Compile(caseID, phase string, seed int64, lock []byte) ([]byte, error) {
	return CompileWithRegistry(catalog.Builtins(), caseID, phase, seed, lock)
}

// CompileWithRegistry routes registered operation kinds through shared planners.
func CompileWithRegistry(registry *catalog.Registry, caseID, phase string, seed int64, lock []byte) ([]byte, error) {
	if registry == nil {
		return nil, fmt.Errorf("missing registry")
	}

	protocol, ok := registry.Get(caseID)
	if !ok {
		return nil, fmt.Errorf("unsupported case %s", caseID)
	}

	if protocol.Kind == "placement" {
		return compilePlacement(protocol, phase, seed, lock)
	}

	if phase != modePreview {
		return nil, fmt.Errorf("unfrozen protocol permits preview only")
	}

	return compilePreview(protocol, seed)
}

func compilePlacement(protocol dsl.Protocol, phase string, seed int64, lock []byte) ([]byte, error) {
	if phase != "smoke" || protocol.Placement == nil {
		return nil, fmt.Errorf("unsupported placement phase")
	}

	d := protocol.Placement
	if len(d.Profiles) != 2 {
		return nil, fmt.Errorf("invalid profiles")
	}

	digest, err := lockfile.Digest(lock)
	if err != nil {
		return nil, err
	}

	doc := map[string]any{
		"analysis":      map[string]any{"allow_verdict": false, "unit": "paired-burst-block"},
		bindingLabel:    "required",
		valueBlocks:     []Block{{ID: "b001", OrderedCells: []Cell{{"p01", d.Profiles[0]}, {"p02", d.Profiles[1]}}}},
		valueCase:       protocol.ID,
		valueClaims:     d.Claims,
		valueFormat:     "k8labs.design/v1",
		"lock_sha256":   digest,
		"metrics":       d.Metrics,
		"ordering":      "fixed-control-first/v1",
		fieldPhase:      phase,
		"requirements":  d.Requirements,
		"revision":      protocol.Revision,
		fieldSeed:       seed,
		"source_commit": "5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed",
		"workload":      d.Workload,
	}

	return marshal(doc)
}

func compilePreview(protocol dsl.Protocol, seed int64) ([]byte, error) {
	switch protocol.Kind {
	case "factorial":
		return CompileFactorial(protocol, seed)
	case "classic":
		return CompileClassic(protocol, seed)
	case "topology":
		return compileTopologyPreview(protocol, seed)
	case "qos", "modes", "delta", "steal":
		return compileKernelPreview(protocol, seed)
	case "cpu":
		return compileCPULimitsPreview(protocol, seed)
	case "phase8":
		return nil, fmt.Errorf("phase 8 requires explicit factor and budget inputs")
	default:
		return nil, fmt.Errorf("unsupported operation kind")
	}
}

func compileTopologyPreview(protocol dsl.Protocol, seed int64) ([]byte, error) {
	return marshal(
		map[string]any{
			valueFormat:          "k8labs.topology-preview/v1",
			valueCase:            protocol.ID,
			"executable":         false,
			valueClaims:          []string{labLabel, "workload-cluster", "control-plane-scheduler"},
			"profile":            "topology-spread",
			fieldPhase:           modePreview,
			valueBlocks:          []Block{{ID: "b001", OrderedCells: []Cell{{ID: "b001-p01", Profile: "topology-spread"}}}},
			"units":              map[string]string{"max_skew": "count"},
			"exclusions":         []string{incompleteBlocksLabel, valueSyntheticEvidenceFromConfirmatoryAnalysis},
			"topology_key":       "topology.kubernetes.io/zone",
			"when_unsatisfiable": "DoNotSchedule",
			"max_skew":           1,
			"eligible_domains":   3,
			"cost":               CostEstimate{Cells: 1},
			"unresolved":         []string{"verified eligible domains", "baseline counts", bindingLabel, "workload freeze"},
			fieldSeed:            seed,
		},
	)
}

func compileKernelPreview(protocol dsl.Protocol, seed int64) ([]byte, error) {
	switch protocol.Kind {
	case "qos":
		p := kernel.QoS(seed)
		p.Case = protocol.ID

		return marshal(p)
	case "modes":
		p, err := kernel.Modes(1, seed)
		if err != nil {
			return nil, err
		}

		p.Case = protocol.ID

		return marshal(p)
	case "delta":
		p, err := kernel.Delta(1, seed)
		if err != nil {
			return nil, err
		}

		p.Case = protocol.ID

		return marshal(p)
	default:
		p, err := kernel.Steal(1, seed)
		if err != nil {
			return nil, err
		}

		p.Case = protocol.ID

		return marshal(p)
	}
}

func compileCPULimitsPreview(protocol dsl.Protocol, seed int64) ([]byte, error) {
	blocks, err := cpulimits.Schedule(1, seed)
	if err != nil {
		return nil, err
	}

	return marshal(
		map[string]any{
			valueFormat:  "k8labs.cpu-limits-preview/v1",
			fieldPhase:   modePreview,
			fieldSeed:    seed,
			"units":      map[string]string{"request_millicores": "millicores", "limit_millicores": "millicores"},
			"exclusions": []string{incompleteBlocksLabel, valueSyntheticEvidenceFromConfirmatoryAnalysis},
			valueCase:    protocol.ID,
			"ordering":   "cpu-limits-order/v1",
			"executable": false,
			valueClaims:  []string{labLabel, "workload-cluster"},
			"cost":       CostEstimate{Cells: 36},
			valueBlocks:  blocks,
			"unresolved": []string{"frozen sample count", bindingLabel, "workload and observer inputs"},
		},
	)
}

func marshal(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}
