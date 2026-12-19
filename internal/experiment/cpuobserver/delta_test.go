package cpuobserver

import "testing"

func TestSnapshotDeltasIdentityAndCounters(t *testing.T) {
	makeSnapshot := func(time string, n uint64) Snapshot {
		return Snapshot{
			Protocol:   "cpu-limits-v1",
			RunID:      "r",
			BlockID:    1,
			CellID:     "cell",
			Node:       "node",
			PodUID:     "uid",
			CapturedAt: time,
			Levels: []SnapshotLevel{
				{
					Path:    "pod",
					Kind:    "pod_slice",
					CPUStat: map[string]uint64{"usage_usec": n, "nr_periods": n, "nr_throttled": n, "throttled_usec": n},
				},
			},
		}
	}
	before := makeSnapshot("2026-01-01T00:00:00Z", 4)
	after := makeSnapshot("2026-01-01T00:00:01Z", 7)

	got, err := SnapshotDeltas(before, after)
	if err != nil || len(got) != 1 || got[0].CPUStat["usage_usec"] != 3 {
		t.Fatalf("delta: %+v %v", got, err)
	}

	for _, change := range []func(*Snapshot){func(s *Snapshot) { s.PodUID = otherLabel }, func(s *Snapshot) { s.Levels[0].Path = otherLabel }, func(s *Snapshot) { s.Levels[0].CPUStat["nr_periods"] = 1 }, func(s *Snapshot) { s.CapturedAt = before.CapturedAt }, func(s *Snapshot) { s.Levels = append(s.Levels, s.Levels[0]) }} {
		bad := makeSnapshot("2026-01-01T00:00:01Z", 7)
		change(&bad)

		if _, err := SnapshotDeltas(before, bad); err == nil {
			t.Fatal("invalid snapshot accepted")
		}
	}
}
