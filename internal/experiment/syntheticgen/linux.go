package syntheticgen

import (
	"fmt"
	"math"
	"strings"
)

var linuxWorkloads = []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"}
var linuxSchedulers = []string{"eevdf", "scx_bpfland", "scx_lavd", "scx_mavd", "scx_mlfq", "scx_nitosis"}

// LinuxRows generates deterministic synthetic factorial input; these rows are
// never measurements or eligible confirmatory evidence. full adds the legacy
// 12-block second throttling metric used by the migration fixture.
func LinuxRows(injected, full bool) []map[string]string {
	blocks, seed := 6, uint32(11)
	if full {
		blocks, seed = 12, 23
	}
	rng := New(seed)
	rows := make([]map[string]string, 0, len(linuxWorkloads)*blocks*18)
	for wi, workload := range linuxWorkloads {
		for block := 0; block < blocks; block++ {
			id := fmt.Sprintf("%s-%d", workload, block)
			for _, policy := range []string{"unlimited", "limited"} {
				for _, scheduler := range linuxSchedulers {
					value := 1000 * float64(wi+1)
					if policy == "limited" {
						value *= 0.90
					}
					if injected && scheduler == "scx_mavd" && policy == "limited" {
						value *= 0.80
					}
					value *= math.Exp(rng.Gauss(0, 0.01))
					rows = append(rows, map[string]string{"block_id": id, "workload": workload, "scheduler": scheduler, "policy": policy, "metric": "throughput_ops", "direction": "higher-is-better", "value": fmt.Sprintf("%.3f", value)})
				}
			}
			for _, scheduler := range linuxSchedulers {
				ratio := 0.15 * math.Exp(rng.Gauss(0, 0.02))
				if injected && scheduler == "scx_mavd" {
					ratio *= 1.30
				}
				rows = append(rows, map[string]string{"block_id": fmt.Sprintf("%s-throttle-%d", workload, block), "workload": workload, "scheduler": scheduler, "policy": "limited", "metric": "throttled_period_ratio", "direction": "lower-is-better", "value": fmt.Sprintf("%.5f", ratio)})
			}
		}
	}
	if full {
		extra := make([]map[string]string, 0, len(linuxWorkloads)*blocks*6)
		for i, row := range rows {
			if row["metric"] != "throttled_period_ratio" {
				continue
			}
			row["block_id"] = strings.Replace(row["block_id"], "-throttle-", "-", 1)
			measured := 100000 + (i * 7919 % 2001) - 1000
			if row["scheduler"] == "scx_mavd" {
				measured = measured * 13 / 10
			}
			clone := make(map[string]string, len(row))
			for k, v := range row {
				clone[k] = v
			}
			clone["metric"] = "throttled_usec"
			clone["value"] = fmt.Sprint(measured)
			extra = append(extra, clone)
		}
		rows = append(rows, extra...)
	}
	return rows
}
