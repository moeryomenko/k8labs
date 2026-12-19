package cpuobserver

import (
	"errors"
	"reflect"
	"time"
)

type CounterDelta struct {
	Kind    string            `json:"kind"`
	Path    string            `json:"path"`
	CPUStat map[string]uint64 `json:"cpu_stat"`
}

// SnapshotDeltas requires the same run, Pod and hierarchy with forward time.
// This compares recorded identity only; it cannot establish continuous ownership.
func SnapshotDeltas(before, after Snapshot) ([]CounterDelta, error) {
	if snapshotIdentityMismatch(before, after) || before.PodUID == "" || before.PodUID != after.PodUID ||
		!reflect.DeepEqual(before.Scheduler, after.Scheduler) {
		return nil, errors.New("snapshot identity mismatch")
	}

	prior, priorErr := indexPriorSnapshot(before, after)
	if priorErr != nil {
		return nil, priorErr
	}

	return calculateSnapshotLevelDeltas(after, prior)
}

func snapshotIdentityMismatch(before, after Snapshot) bool {
	return before.Protocol != "cpu-limits-v1" || after.Protocol != before.Protocol || before.RunID == "" ||
		before.RunID != after.RunID ||
		before.BlockID < 1 ||
		before.BlockID != after.BlockID ||
		before.CellID == "" ||
		before.CellID != after.CellID ||
		before.Node == "" ||
		before.Node != after.Node
}

func indexPriorSnapshot(before, after Snapshot) (map[string]*SnapshotLevel, error) {
	start, err := time.Parse(time.RFC3339Nano, before.CapturedAt)
	if err != nil {
		return nil, err
	}

	end, err := time.Parse(time.RFC3339Nano, after.CapturedAt)
	if err != nil || !end.After(start) {
		return nil, errors.New("invalid snapshot times")
	}

	prior := map[string]*SnapshotLevel{}

	for i := range before.Levels {
		l := &before.Levels[i]
		if l.Path == "" || l.Kind == "" {
			return nil, errors.New("missing cgroup identity")
		}

		if _, ok := prior[l.Path]; ok {
			return nil, errors.New("duplicate cgroup path")
		}

		prior[l.Path] = l
	}

	if len(prior) == 0 {
		return nil, errors.New("empty hierarchy")
	}

	return prior, nil
}

func calculateSnapshotLevelDeltas(after Snapshot, prior map[string]*SnapshotLevel) ([]CounterDelta, error) {
	result := make([]CounterDelta, 0, len(after.Levels))
	for i := range after.Levels {
		l := &after.Levels[i]

		old, ok := prior[l.Path]
		if !ok || old.Kind != l.Kind || old.ScopeType != l.ScopeType {
			return nil, errors.New("cgroup hierarchy changed")
		}

		delete(prior, l.Path)

		counters := map[string]uint64{}

		for _, key := range []string{"usage_usec", "nr_periods", "nr_throttled", "throttled_usec"} {
			a, aok := old.CPUStat[key]

			b, bok := l.CPUStat[key]
			if !aok || !bok || b < a {
				return nil, errors.New("missing or decreasing counter")
			}

			counters[key] = b - a
		}

		result = append(result, CounterDelta{l.Kind, l.Path, counters})
	}

	if len(prior) != 0 {
		return nil, errors.New("cgroup hierarchy missing")
	}

	return result, nil
}
