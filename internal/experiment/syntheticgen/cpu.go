package syntheticgen

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func cpuBlockColumns() []string {
	return []string{
		fieldBlockId,
		valueCellId,
		"condition",
		"finished_at",
		"node",
		fieldPhase,
		"pod_uid",
		valuePolicy,
		"position",
		valueProtocol,
		fieldRunId,
		fieldSeed,
		"started_at",
		commandStatus,
		valueWorkload,
		modeSynthetic,
	}
}

func cpuCgroupColumns() []string {
	return []string{
		fieldBlockId,
		"captured_at",
		valueCellId,
		"key",
		"level",
		"path",
		valueProtocol,
		fieldRunId,
		fieldUnit,
		valueKey,
		"window",
		modeSynthetic,
	}
}

func cpuMetricColumns() []string {
	return []string{
		fieldBlockId,
		valueCellId,
		"labels_json",
		fieldMetric,
		valueProtocol,
		fieldRunId,
		"source",
		"timestamp",
		fieldUnit,
		valueKey,
		modeSynthetic,
	}
}

// CPUPhase generates the legacy marked synthetic pilot or confirmatory inputs.
func CPUPhase(phase string) (blocks, cgroups, metrics []map[string]string, err error) {
	if phase != modePilot && phase != modeConfirmatory {
		return nil, nil, nil, fmt.Errorf("invalid synthetic phase")
	}
	const seed = 20261024
	rng := New(seed)
	if phase == modeConfirmatory {
		rng = New(seed + 1)
	}
	orderRng := New(seed)
	throughput := map[string]float64{"cpu-bound": 1000, "io-bound": 800, "memory-bound": 600, "hybrid": 500}
	latency := map[string]float64{"io-bound": 12, "hybrid": 25}
	effects := map[string]float64{
		"fit":            1,
		"best-effort":    0.94,
		"request-low":    0.96,
		"request-high":   1.01,
		"guaranteed-low": 0.89,
		"burstable-low":  0.86,
	}
	clone := func(src map[string]string) map[string]string {
		v := make(map[string]string, len(src)+12)
		for k, x := range src {
			v[k] = x
		}
		return v
	}
	for block := 1; block <= 3; block++ {
		pool := cpulimits.Cells()
		ordered := make([]cpulimits.Cell, len(pool))
		for i := range ordered {
			j := orderRng.below(len(pool) - i)
			ordered[i] = pool[j]
			pool[j] = pool[len(pool)-i-1]
		}
		for pos, c := range ordered {
			noise := math.Exp(rng.Gauss(0, 0.01))
			effect := effects[c.Policy]
			value := throughput[c.Workload] * effect * noise
			quota := "max"
			if c.Limit != nil {
				quota = strconv.Itoa(*c.Limit * 100)
			}
			weight := 1
			if c.Request != nil && *c.Request > weight {
				weight = *c.Request
			}
			ratio := 0.02
			if c.Limit != nil {
				ratio = math.Min(.75, .10+(1-effect)*2)
			}
			throttled := int(math.RoundToEven(150 * ratio))
			usage := int64(math.RoundToEven(10 * effect * noise * 1000000))
			base := map[string]string{
				valueProtocol: "cpu-limits-v1",
				fieldRunId:    "synthetic-" + phase,
				fieldBlockId:  fmt.Sprintf("synthetic-%02d", block),
				valueCellId:   c.ID,
				modeSynthetic: "true",
			}
			row := clone(base)
			for k, v := range map[string]string{fieldPhase: phase, fieldSeed: strconv.Itoa(seed), "position": strconv.Itoa(pos + 1), valueWorkload: c.Workload, valuePolicy: c.Policy, "condition": c.Condition, "node": "synthetic-worker", "pod_uid": fmt.Sprintf("synthetic-%s-%d-%d", phase, block, pos+1), commandStatus: "complete", "started_at": "2026-10-24T00:00:00Z", "finished_at": fixtureTimestamp} {
				row[k] = v
			}
			blocks = append(blocks, row)
			cg := func(key, val, unit, window string) {
				x := clone(base)
				for k, v := range map[string]string{"captured_at": fixtureTimestamp, "window": window, "level": "container_leaf", "path": "/synthetic/" + c.ID, "key": key, valueKey: val, fieldUnit: unit} {
					x[k] = v
				}
				cgroups = append(cgroups, x)
			}
			cg("cpu.stat.usage_usec", strconv.FormatInt(usage, 10), "microseconds", "measurement_delta")
			cg("cpu.stat.nr_periods", "150", "count", "measurement_delta")
			cg("cpu.stat.nr_throttled", strconv.Itoa(throttled), "count", "measurement_delta")
			cg("cpu.stat.throttled_usec", strconv.Itoa(throttled*30000), "microseconds", "measurement_delta")
			cg("cpu.max.quota", quota, "microseconds", "end")
			cg("cpu.max.period", "100000", "microseconds", "end")
			cg("cpu.weight", strconv.Itoa(weight), "weight", "end")
			for _, p := range []struct{ k, v string }{{"cpu.pressure.some_total_usec", "1000000"}, {"cpu.pressure.full_total_usec", "250000"}} {
				cg(p.k, "0", "microseconds", "start")
				cg(p.k, p.v, "microseconds", "end")
			}
			metric := func(key, val, unit string) {
				x := clone(base)
				for k, v := range map[string]string{"timestamp": fixtureTimestamp, "source": "synthetic-workload", fieldMetric: key, valueKey: val, fieldUnit: unit, "labels_json": `{"synthetic":true}`} {
					x[k] = v
				}
				metrics = append(metrics, x)
			}
			metric("throughput", fmt.Sprintf("%.6f", value), "operations_per_second")
			if l, ok := latency[c.Workload]; ok {
				metric("latency_p99_ms", fmt.Sprintf("%.6f", l/effect*noise), "milliseconds")
			}
		}
	}
	return blocks, cgroups, metrics, nil
}

// WriteCSV writes synthetic rows with the frozen source column order.
func WriteCSV(out io.Writer, columns []string, rows []map[string]string) error {
	w := csv.NewWriter(out)
	if err := w.Write(columns); err != nil {
		return err
	}
	for _, row := range rows {
		v := make([]string, len(columns))
		for i, k := range columns {
			v[i] = row[k]
		}
		if err := w.Write(v); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}
