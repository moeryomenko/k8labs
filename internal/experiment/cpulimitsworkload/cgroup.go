package cpulimitsworkload

import "fmt"

// Probe identifies the Pod and experiment cell whose cumulative cgroup counters
// were observed. It does not assert that the observation is live or admitted.
type Probe struct {
	Protocol string        `json:"protocol"`
	RunID    string        `json:"run_id"`
	BlockID  int           `json:"block_id"`
	CellID   string        `json:"cell_id"`
	Node     string        `json:"node"`
	PodUID   string        `json:"pod_uid"`
	Levels   []CgroupLevel `json:"levels"`
}
type CgroupLevel struct {
	Kind    string            `json:"kind"`
	Path    string            `json:"path"`
	CPUStat map[string]uint64 `json:"cpu_stat"`
}

// CounterDeltas pairs all levels of the same Pod and cell. Missing levels,
// duplicate paths, changed kind, absent counters and counter resets fail closed.
func CounterDeltas(before, after Probe) ([]CgroupLevel, error) {
	if probeIdentityMismatch(before, after) || before.PodUID == "" || before.PodUID != after.PodUID {
		return nil, fmt.Errorf("mismatched probe identity")
	}

	if len(before.Levels) == 0 || len(before.Levels) != len(after.Levels) {
		return nil, fmt.Errorf("missing cgroup levels")
	}

	requiredCounters := []string{"usage_usec", "nr_periods", "nr_throttled", "throttled_usec"}

	old := make(map[string]CgroupLevel, len(before.Levels))
	for _, level := range before.Levels {
		if level.Path == "" || level.Kind == "" {
			return nil, fmt.Errorf("missing level identity")
		}

		if _, exists := old[level.Path]; exists {
			return nil, fmt.Errorf("duplicate cgroup path")
		}

		old[level.Path] = level
	}

	return calculateLevelDeltas(after, requiredCounters, old)
}

func probeIdentityMismatch(before, after Probe) bool {
	return before.Protocol != "cpu-limits-v1" || before.Protocol != after.Protocol || before.RunID == "" ||
		before.RunID != after.RunID ||
		before.BlockID < 1 ||
		before.BlockID != after.BlockID ||
		before.CellID == "" ||
		before.CellID != after.CellID ||
		before.Node == "" ||
		before.Node != after.Node
}

func calculateLevelDeltas(after Probe, requiredCounters []string, old map[string]CgroupLevel) ([]CgroupLevel, error) {
	out := make([]CgroupLevel, 0, len(after.Levels))
	for _, level := range after.Levels {
		prior, ok := old[level.Path]
		if !ok || level.Kind != prior.Kind {
			return nil, fmt.Errorf("cgroup identity changed")
		}

		delete(old, level.Path)

		counters := make(map[string]uint64, len(requiredCounters))
		for _, key := range requiredCounters {
			a, aok := prior.CPUStat[key]

			b, bok := level.CPUStat[key]
			if !aok || !bok || b < a {
				return nil, fmt.Errorf("missing or reset cgroup counter %s", key)
			}

			counters[key] = b - a
		}

		out = append(out, CgroupLevel{Kind: level.Kind, Path: level.Path, CPUStat: counters})
	}

	if len(old) != 0 {
		return nil, fmt.Errorf("missing cgroup levels")
	}

	return out, nil
}
