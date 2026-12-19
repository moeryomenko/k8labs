package cpulimits

import (
	"strings"
	"testing"
)

func TestMappingCgroupParametersAndIdentity(t *testing.T) {
	blocks := "protocol,run_id,block_id,cell_id,phase,status,workload,policy,condition\ncpu-limits-v1,r,b,solo-cpu-bound-fit,pilot,complete,cpu-bound,fit,solo\n"
	header := "protocol,run_id,block_id,cell_id,level,window,key,value\n"
	cgroups := header + "cpu-limits-v1,r,b,solo-cpu-bound-fit,container_leaf,end,cpu.weight,100\n" + "cpu-limits-v1,r,b,solo-cpu-bound-fit,container_leaf,end,cpu.max.quota,100000\n" + "cpu-limits-v1,r,b,solo-cpu-bound-fit,container_leaf,end,cpu.max.period,100000\n"
	run := func(b, c string) ([]CgroupMapping, error) {
		return MapCgroups(strings.NewReader(b), strings.NewReader(c), modePilot, false)
	}

	rows, err := run(blocks, cgroups)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 1 || *rows[0].Request != 2000 || *rows[0].Limit != 2000 || rows[0].PodWeight != "not recorded" ||
		rows[0].ContainerWeight != "100" ||
		rows[0].ContainerMax != "100000 100000" {
		t.Fatalf("bad mapping: %+v", rows)
	}

	for _, bad := range []string{strings.Replace(cgroups, ",r,b,", ",foreign,b,", 1), strings.Replace(cgroups, ",100\n", ",NaN\n", 1)} {
		if _, err := run(blocks, bad); err == nil {
			t.Fatal("accepted invalid mapping")
		}
	}
}
