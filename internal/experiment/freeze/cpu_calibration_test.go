package freeze

import (
	"strings"
	"testing"
)

const (
	pilotBlocks = "run_id,block_id,cell_id,workload,policy,status,phase,synthetic\nr,b1,c1,cpu-bound,burstable-low,complete,pilot,false\nr,b2,c1,cpu-bound,burstable-low,complete,pilot,false\n"
	pilotGroups = "run_id,block_id,cell_id,window,level,key,value\nr,b1,c1,measurement_delta,pod_slice,cpu.stat.nr_periods,20\nr,b1,c1,measurement_delta,pod_slice,cpu.stat.nr_throttled,5\nr,b1,c1,end,pod_slice,cpu.max.quota,50000\nr,b1,c1,end,pod_slice,cpu.max.period,100000\nr,b2,c1,measurement_delta,pod_slice,cpu.stat.nr_periods,20\nr,b2,c1,measurement_delta,pod_slice,cpu.stat.nr_throttled,7\nr,b2,c1,end,pod_slice,cpu.max.quota,50000\nr,b2,c1,end,pod_slice,cpu.max.period,100000\n"
)

func TestCalibrateCPUPreservesEvidenceAndFailure(t *testing.T) {
	v, err := CalibrateCPU(strings.NewReader(pilotBlocks), strings.NewReader(pilotGroups))
	if err != nil {
		t.Fatal(err)
	}

	if v.Status != statusFAIL || len(v.Policies) != 4 {
		t.Fatalf("result=%+v", v)
	}

	p := v.Policies[0]
	if p.Workload != workloadCpuBound || p.Status != statusPASS || p.Low != 500 || len(p.Evidence) != 2 ||
		p.Evidence[0].Ratio != .25 ||
		p.Evidence[1].Ratio != .35 {
		t.Fatalf("policy=%+v", p)
	}

	for _, p := range v.Policies[1:] {
		if p.Status != statusFAIL || p.Limitation == nil {
			t.Fatal("missing unsupported workload failure")
		}
	}
}

func TestCalibrateCPURejectsAmbiguousOrSyntheticInput(t *testing.T) {
	for _, tc := range []struct{ name, blocks, groups string }{{"synthetic", strings.Replace(pilotBlocks, "pilot,false", "pilot,true", 1), pilotGroups}, {"wrong phase", strings.Replace(pilotBlocks, "pilot,false", "confirmatory,false", 1), pilotGroups}, {"duplicate cell", pilotBlocks + "r,b1,c1,cpu-bound,burstable-low,complete,pilot,false\n", pilotGroups}, {"conflicting quota", pilotBlocks, pilotGroups + "r,b1,c1,start,pod_slice,cpu.max.quota,60000\n"}, {"missing quota", pilotBlocks, strings.Replace(pilotGroups, "r,b1,c1,end,pod_slice,cpu.max.quota,50000\n", "", 1)}, {"invalid ratio", pilotBlocks, strings.Replace(pilotGroups, "nr_throttled,5", "nr_throttled,21", 1)}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CalibrateCPU(strings.NewReader(tc.blocks), strings.NewReader(tc.groups)); err == nil {
				t.Fatal("ambiguous input accepted")
			}
		})
	}
}

func TestCalibrateCPUNeverJoinsDifferentRun(t *testing.T) {
	groups := strings.ReplaceAll(pilotGroups, "r,b1,", "other,b1,")

	v, err := CalibrateCPU(strings.NewReader(pilotBlocks), strings.NewReader(groups))
	if err != nil {
		t.Fatal(err)
	}

	if len(v.Policies[0].Evidence) != 1 || v.Policies[0].Evidence[0].Block != "b2" {
		t.Fatal("cross-run join")
	}
}

func TestCalibrateCPURejectsUntrustedProvenanceEverywhere(t *testing.T) {
	add := func(csv, col, value string) string {
		lines := strings.Split(strings.TrimSuffix(csv, "\n"), "\n")

		lines[0] += "," + col
		for i := 1; i < len(lines); i++ {
			lines[i] += "," + value
		}

		return strings.Join(lines, "\n") + "\n"
	}
	for _, tc := range []struct{ name, blocks, groups string }{
		{"synthetic group", pilotBlocks, add(pilotGroups, "synthetic", "true")},
		{"unknown group provenance", pilotBlocks, add(pilotGroups, "synthetic", "unknown")},
		{"empty group provenance", pilotBlocks, add(pilotGroups, "synthetic", "")},
		{"bad group protocol", pilotBlocks, add(pilotGroups, "protocol", "foreign")},
		{"bad block protocol", add(pilotBlocks, "protocol", "foreign"), pilotGroups},
		{"unknown block provenance", strings.Replace(pilotBlocks, "pilot,false", "pilot,unknown", 1), pilotGroups},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CalibrateCPU(strings.NewReader(tc.blocks), strings.NewReader(tc.groups))
			if err == nil || got.Status != statusFAIL {
				t.Fatalf("status=%s err=%v", got.Status, err)
			}
		})
	}

	goodGroups := add(add(pilotGroups, "synthetic", "false"), "protocol", cpuLimitsV1Label)
	if _, err := CalibrateCPU(strings.NewReader(pilotBlocks), strings.NewReader(goodGroups)); err != nil {
		t.Fatal(err)
	}
}
