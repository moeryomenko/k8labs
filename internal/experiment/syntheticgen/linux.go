package syntheticgen

import (
	"fmt"
	"math"
	"strings"
)

func linuxSchedulers() []string {
	return []string{"eevdf", "scx_bpfland", "scx_lavd", policyScxMavd, "scx_mlfq", "scx_nitosis"}
}

// LinuxRows generates deterministic synthetic factorial input; these rows are
// never measurements or eligible confirmatory evidence. full adds the legacy
// 12-block second throttling metric used by the migration fixture.
func LinuxRows(injected, full bool) []map[string]string {
	linuxWorkloads := []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"}
	schedulers := linuxSchedulers()

	blocks, seed := 6, uint32(11)
	if full {
		blocks, seed = 12, 23
	}

	rng := New(seed)

	rows := make([]map[string]string, 0, len(linuxWorkloads)*blocks*18)
	for wi, workload := range linuxWorkloads {
		for block := 0; block < blocks; block++ {
			rows = appendLinuxBlockRows(rows, rng, injected, wi, workload, block, schedulers)
		}
	}

	return addFullThrottlingRows(full, linuxWorkloads, blocks, rows)
}

func appendLinuxBlockRows(
	rows []map[string]string,
	rng *Random,
	injected bool,
	wi int,
	workload string,
	block int,
	schedulers []string,
) []map[string]string {
	id := fmt.Sprintf("%s-%d", workload, block)

	for _, policy := range []string{"unlimited", modeLimited} {
		for _, scheduler := range schedulers {
			value := 1000 * float64(wi+1)
			if policy == modeLimited {
				value *= 0.90
			}

			if injectedThroughput(injected, scheduler, policy) {
				value *= 0.80
			}

			value *= math.Exp(rng.Gauss(0, 0.01))
			rows = append(rows, map[string]string{
				fieldBlockId:  id,
				valueWorkload: workload,
				"scheduler":   scheduler,
				valuePolicy:   policy,
				fieldMetric:   "throughput_ops",
				"direction":   "higher-is-better",
				valueKey:      fmt.Sprintf("%.3f", value),
			})
		}
	}

	for _, scheduler := range schedulers {
		ratio := 0.15 * math.Exp(rng.Gauss(0, 0.02))
		if injectedThrottle(injected, scheduler) {
			ratio *= 1.30
		}

		rows = append(rows, map[string]string{
			fieldBlockId:  fmt.Sprintf("%s-throttle-%d", workload, block),
			valueWorkload: workload,
			"scheduler":   scheduler,
			valuePolicy:   modeLimited,
			fieldMetric:   "throttled_period_ratio",
			"direction":   "lower-is-better",
			valueKey:      fmt.Sprintf("%.5f", ratio),
		})
	}

	return rows
}

func injectedThroughput(injected bool, scheduler, policy string) bool {
	return injected && scheduler == policyScxMavd && policy == modeLimited
}

func injectedThrottle(injected bool, scheduler string) bool {
	return injected && scheduler == policyScxMavd
}

func addFullThrottlingRows(
	full bool,
	linuxWorkloads []string,
	blocks int,
	rows []map[string]string,
) []map[string]string {
	if full {
		extra := make([]map[string]string, 0, len(linuxWorkloads)*blocks*6)

		for i, row := range rows {
			if row[fieldMetric] != "throttled_period_ratio" {
				continue
			}

			row[fieldBlockId] = strings.Replace(row[fieldBlockId], "-throttle-", "-", 1)

			measured := 100000 + (i * 7919 % 2001) - 1000
			if row["scheduler"] == policyScxMavd {
				measured = measured * 13 / 10
			}

			clone := make(map[string]string, len(row))
			for k, v := range row {
				clone[k] = v
			}

			clone[fieldMetric] = "throttled_usec"
			clone[valueKey] = fmt.Sprint(measured)
			extra = append(extra, clone)
		}

		rows = append(rows, extra...)
	}

	return rows
}
