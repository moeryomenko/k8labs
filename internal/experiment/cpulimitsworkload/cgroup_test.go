package cpulimitsworkload

import "testing"

func TestCounterDeltas(t *testing.T) {
	probe := func() Probe {
		return Probe{
			Protocol: "cpu-limits-v1",
			RunID:    valueRun,
			BlockID:  1,
			CellID:   fieldCell,
			Node:     nodeLabel,
			PodUID:   uidKey,
			Levels: []CgroupLevel{
				{
					Kind:    "pod_slice",
					Path:    valuePod,
					CPUStat: map[string]uint64{"usage_usec": 10, "nr_periods": 10, "nr_throttled": 10, "throttled_usec": 10},
				},
			},
		}
	}
	before, after := probe(), probe()
	after.Levels[0].CPUStat["usage_usec"] = 25

	got, err := CounterDeltas(before, after)
	if err != nil || len(got) != 1 || got[0].CPUStat["usage_usec"] != 15 {
		t.Fatalf("delta %v, %v", got, err)
	}

	tests := []struct {
		name   string
		mutate func(*Probe)
	}{
		{"replacement", func(p *Probe) { p.PodUID = "other" }},
		{"wrong block", func(p *Probe) { p.BlockID = 2 }},
		{"missing level", func(p *Probe) { p.Levels = nil }},
		{"wrong kind", func(p *Probe) { p.Levels[0].Kind = fieldContainerScope }},
		{"missing counter", func(p *Probe) { delete(p.Levels[0].CPUStat, "nr_periods") }},
		{"counter reset", func(p *Probe) { p.Levels[0].CPUStat["usage_usec"] = 1 }},
		{"duplicate", func(p *Probe) { p.Levels = append(p.Levels, p.Levels[0]) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, a := probe(), probe()
			tt.mutate(&a)

			if _, err := CounterDeltas(b, a); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}
