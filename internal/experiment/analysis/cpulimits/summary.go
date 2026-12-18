package cpulimits

import (
	"errors"
	"strconv"
)

//go:fix inline
func pointer(v float64) *float64 { return new(v) }
func summarize(c *Cell) error {
	metrics := map[string][]string{"cpu-bound": {"bogo_ops_per_second", "ops_per_second", "throughput"}, "io-bound": {"requests_per_second", "throughput"}, "memory-bound": {"bogo_ops_per_second", "ops_per_second", "throughput"}, "hybrid": {"frames_per_second", "throughput"}}
	for _, name := range metrics[c.Workload] {
		if v, ok := c.Metrics[name]; ok {
			c.Throughput = new(v)
			break
		}
	}
	for _, name := range []string{"latency_p99_ms", "p99_latency_ms"} {
		if v, ok := c.Metrics[name]; ok {
			c.Latency = new(v)
			break
		}
	}
	for key, target := range map[string]**float64{"cpu.stat.usage_usec": &c.CPUUsage, "cpu.stat.throttled_usec": &c.ThrottledTime, "cpu.pressure.some_total_usec": &c.PSISome, "cpu.pressure.full_total_usec": &c.PSIFull} {
		if v, ok := c.CgroupDeltas[key]; ok {
			*target = new(v / 1e6)
		}
	}
	periods, pok := c.CgroupDeltas["cpu.stat.nr_periods"]
	throttled, tok := c.CgroupDeltas["cpu.stat.nr_throttled"]
	if pok && tok && throttled > periods {
		return errors.New("throttled periods exceed total")
	}
	if pok && tok && periods > 0 {
		c.ThrottledRatio = new(throttled / periods)
	}
	usage, uok := c.CgroupDeltas["cpu.stat.usage_usec"]
	quota, qerr := strconv.ParseFloat(c.CgroupParameters["cpu.max.quota"], 64)
	_, periodOK := c.CgroupParameters["cpu.max.period"]
	if uok && pok && periodOK && qerr == nil && quota > 0 && periods > 0 {
		c.QuotaUtilization = new(usage / (quota * periods))
	}
	return nil
}
