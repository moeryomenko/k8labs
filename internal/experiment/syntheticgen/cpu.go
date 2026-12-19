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

type cpuPhaseGenerator struct {
	phase      string
	seed       int
	rng        *Random
	orderRng   *Random
	throughput map[string]float64
	latency    map[string]float64
	effects    map[string]float64
}

type cpuCellRows struct {
	block   map[string]string
	cgroups []map[string]string
	metrics []map[string]string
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

	g := cpuPhaseGenerator{
		phase:    phase,
		seed:     seed,
		rng:      rng,
		orderRng: New(seed),
		throughput: map[string]float64{
			"cpu-bound":    1000,
			"io-bound":     800,
			"memory-bound": 600,
			"hybrid":       500,
		},
		latency: map[string]float64{"io-bound": 12, "hybrid": 25},
		effects: map[string]float64{
			"fit":            1,
			"best-effort":    0.94,
			"request-low":    0.96,
			"request-high":   1.01,
			"guaranteed-low": 0.89,
			"burstable-low":  0.86,
		},
	}
	for block := 1; block <= 3; block++ {
		ordered := g.orderedCells()
		for pos, c := range ordered {
			rows := g.cellRows(block, pos, c)
			blocks = append(blocks, rows.block)
			cgroups = append(cgroups, rows.cgroups...)
			metrics = append(metrics, rows.metrics...)
		}
	}

	return blocks, cgroups, metrics, nil
}

func (g cpuPhaseGenerator) orderedCells() []cpulimits.Cell {
	pool := cpulimits.Cells()

	ordered := make([]cpulimits.Cell, len(pool))
	for i := range ordered {
		j := g.orderRng.below(len(pool) - i)
		ordered[i] = pool[j]
		pool[j] = pool[len(pool)-i-1]
	}

	return ordered
}

func (g cpuPhaseGenerator) cellRows(block, pos int, c cpulimits.Cell) cpuCellRows {
	noise := math.Exp(g.rng.Gauss(0, 0.01))
	effect := g.effects[c.Policy]
	value := g.throughput[c.Workload] * effect * noise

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
	base := cpuBaseRow(g.phase, block, c)
	row := cloneRow(base)
	mergeRow(row, cpuRowDetails(g.phase, g.seed, block, pos, c))

	return cpuCellRows{
		block:   row,
		cgroups: cpuCgroupRows(base, c.ID, usage, throttled, quota, weight),
		metrics: cpuMetricRows(base, g.latency, c.Workload, effect, noise, value),
	}
}

func cpuBaseRow(phase string, block int, c cpulimits.Cell) map[string]string {
	return map[string]string{
		valueProtocol: "cpu-limits-v1",
		fieldRunId:    "synthetic-" + phase,
		fieldBlockId:  fmt.Sprintf("synthetic-%02d", block),
		valueCellId:   c.ID,
		modeSynthetic: "true",
	}
}

func cpuRowDetails(phase string, seed, block, pos int, c cpulimits.Cell) map[string]string {
	return map[string]string{
		fieldPhase:    phase,
		fieldSeed:     strconv.Itoa(seed),
		"position":    strconv.Itoa(pos + 1),
		valueWorkload: c.Workload,
		valuePolicy:   c.Policy,
		"condition":   c.Condition,
		"node":        "synthetic-worker",
		"pod_uid":     fmt.Sprintf("synthetic-%s-%d-%d", phase, block, pos+1),
		commandStatus: "complete",
		"started_at":  "2026-10-24T00:00:00Z",
		"finished_at": fixtureTimestamp,
	}
}

func cloneRow(src map[string]string) map[string]string {
	v := make(map[string]string, len(src)+12)
	for k, x := range src {
		v[k] = x
	}

	return v
}

func mergeRow(dst, src map[string]string) {
	for k, v := range src {
		dst[k] = v
	}
}

type cgroupRowSpec struct {
	key, value, unit, window string
}

func cpuCgroupRows(
	base map[string]string,
	cellID string,
	usage int64,
	throttled int,
	quota string,
	weight int,
) []map[string]string {
	specs := []cgroupRowSpec{
		{"cpu.stat.usage_usec", strconv.FormatInt(usage, 10), unitMicroseconds, windowMeasurement},
		{"cpu.stat.nr_periods", "150", "count", windowMeasurement},
		{"cpu.stat.nr_throttled", strconv.Itoa(throttled), "count", windowMeasurement},
		{"cpu.stat.throttled_usec", strconv.Itoa(throttled * 30000), unitMicroseconds, windowMeasurement},
		{"cpu.max.quota", quota, unitMicroseconds, windowEnd},
		{"cpu.max.period", "100000", unitMicroseconds, windowEnd},
		{"cpu.weight", strconv.Itoa(weight), valueWeight, windowEnd},
	}

	rows := make([]map[string]string, 0, len(specs)+4)
	for _, spec := range specs {
		rows = append(rows, cpuCgroupRow(base, cellID, spec))
	}

	for _, pressure := range []struct{ key, value string }{
		{"cpu.pressure.some_total_usec", "1000000"},
		{"cpu.pressure.full_total_usec", "250000"},
	} {
		rows = append(
			rows,
			cpuCgroupRow(base, cellID, cgroupRowSpec{pressure.key, "0", unitMicroseconds, "start"}),
			cpuCgroupRow(base, cellID, cgroupRowSpec{pressure.key, pressure.value, unitMicroseconds, windowEnd}),
		)
	}

	return rows
}

func cpuCgroupRow(base map[string]string, cellID string, spec cgroupRowSpec) map[string]string {
	x := cloneRow(base)
	mergeRow(x, map[string]string{
		"captured_at": fixtureTimestamp,
		"window":      spec.window,
		"level":       "container_leaf",
		"path":        "/synthetic/" + cellID,
		"key":         spec.key,
		valueKey:      spec.value,
		fieldUnit:     spec.unit,
	})

	return x
}

func cpuMetricRows(
	base map[string]string,
	latency map[string]float64,
	workload string,
	effect, noise, value float64,
) []map[string]string {
	rows := []map[string]string{
		cpuMetricRow(base, "throughput", fmt.Sprintf("%.6f", value), "operations_per_second"),
	}
	if l, ok := latency[workload]; ok {
		rows = append(
			rows,
			cpuMetricRow(base, "latency_p99_ms", fmt.Sprintf("%.6f", l/effect*noise), "milliseconds"),
		)
	}

	return rows
}

func cpuMetricRow(base map[string]string, key, value, unit string) map[string]string {
	x := cloneRow(base)
	mergeRow(x, map[string]string{
		"timestamp":   fixtureTimestamp,
		"source":      "synthetic-workload",
		fieldMetric:   key,
		valueKey:      value,
		fieldUnit:     unit,
		"labels_json": `{"synthetic":true}`,
	})

	return x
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
