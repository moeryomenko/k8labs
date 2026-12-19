// Package cpulimits joins synthetic CPU-limits evidence by run, block and cell.
package cpulimits

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
)

type Cell struct {
	Phase            string             `json:"phase"`
	RunID            string             `json:"run_id"`
	BlockID          string             `json:"block_id"`
	CellID           string             `json:"cell_id"`
	Workload         string             `json:"workload"`
	Policy           string             `json:"policy"`
	Condition        string             `json:"condition"`
	Metrics          map[string]float64 `json:"metrics"`
	CgroupDeltas     map[string]float64 `json:"cgroup_deltas"`
	CgroupParameters map[string]string  `json:"cgroup_parameters"`
	Throughput       *float64           `json:"throughput"`
	Latency          *float64           `json:"latency_p99_ms"`
	CPUUsage         *float64           `json:"cpu_usage_seconds"`
	ThrottledRatio   *float64           `json:"throttled_period_ratio"`
	ThrottledTime    *float64           `json:"throttled_time_seconds"`
	PSISome          *float64           `json:"psi_some_seconds"`
	PSIFull          *float64           `json:"psi_full_seconds"`
	QuotaUtilization *float64           `json:"quota_utilization"`
	Synthetic        bool               `json:"synthetic"`
}
type key struct{ run, block, cell string }

func read(r io.Reader, required []string, synthetic bool) ([]map[string]string, error) {
	reader := csv.NewReader(r)

	header, e := reader.Read()
	if e != nil {
		return nil, e
	}

	indices := map[string]int{}
	for i, h := range header {
		if _, ok := indices[h]; ok {
			return nil, fmt.Errorf("duplicate column %s", h)
		}

		indices[h] = i
	}

	for _, h := range required {
		if _, ok := indices[h]; !ok {
			return nil, fmt.Errorf("missing column %s", h)
		}
	}

	result := []map[string]string{}

	for {
		v, e := reader.Read()
		if e == io.EOF {
			break
		}

		if e != nil {
			return nil, e
		}

		row := map[string]string{}
		if err := decodeCSVRow(synthetic, header, v, row); err != nil {
			return nil, err
		}

		result = append(result, row)
	}

	return result, nil
}

func decodeCSVRow(synthetic bool, header, v []string, row map[string]string) error {
	for i, h := range header {
		row[h] = v[i]
	}

	if row[valueProtocol] != cpuLimitsSchema {
		return errors.New("unsupported evidence protocol")
	}

	value, present := row[syntheticField]
	if (synthetic && (!present || value != "true")) || (!synthetic && present && value != "false") {
		return errors.New("invalid or mixed synthetic evidence")
	}

	return nil
}
func rowKey(r map[string]string) key { return key{r[fieldRunId], r[blockIDField], r[valueCellId]} }
func numeric(s string) (float64, error) {
	v, e := strconv.ParseFloat(s, 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, errors.New("invalid numeric evidence")
	}

	return v, nil
}

// Join refuses missing, duplicated, foreign or non-synthetic evidence.
func Join(blocks, metrics, cgroups io.Reader) ([]Cell, error) {
	return JoinPhase(blocks, metrics, cgroups, phaseConfirmatory)
}

func JoinPhase(blocks, metrics, cgroups io.Reader, phase string) ([]Cell, error) {
	return joinPhase(blocks, metrics, cgroups, phase, true)
}

// JoinUnqualifiedPilot reads historical pilot evidence for descriptive analysis.
// It does not authenticate provenance or authorize confirmatory execution.
func JoinUnqualifiedPilot(blocks, metrics, cgroups io.Reader) ([]Cell, error) {
	return joinPhase(blocks, metrics, cgroups, modePilot, false)
}

// JoinUnqualifiedPhase reads historical rows without authenticating provenance.
func JoinUnqualifiedPhase(blocks, metrics, cgroups io.Reader, phase string) ([]Cell, error) {
	return joinPhase(blocks, metrics, cgroups, phase, false)
}

func joinPhase(blocks, metrics, cgroups io.Reader, phase string, synthetic bool) ([]Cell, error) {
	if phase != modePilot && phase != phaseConfirmatory {
		return nil, errors.New("unsupported phase")
	}

	c, cells, cErr := loadJoinedEvidence(blocks, metrics, cgroups, phase, synthetic)
	if cErr != nil {
		return nil, cErr
	}

	byLevel := map[key]map[string][]map[string]string{}

	for _, r := range c {
		k := rowKey(r)
		if cells[k] == nil {
			return nil, errors.New("cgroup references unknown cell")
		}

		if byLevel[k] == nil {
			byLevel[k] = map[string][]map[string]string{}
		}

		byLevel[k][r["level"]] = append(byLevel[k][r["level"]], r)
	}

	return finalizeEvidenceCells(phase, synthetic, cells, byLevel)
}

func finalizeEvidenceCells(
	phase string,
	synthetic bool,
	cells map[key]*Cell,
	byLevel map[key]map[string][]map[string]string,
) ([]Cell, error) {
	out := make([]Cell, 0, len(cells))
	for k, cell := range cells {
		if len(cell.Metrics) == 0 {
			return nil, errors.New("cell missing metrics")
		}

		var selected []map[string]string

		for _, level := range []string{"container_leaf", "container_scope", "pod_slice"} {
			if len(byLevel[k][level]) > 0 {
				selected = byLevel[k][level]
				break
			}
		}

		if err := collectCellCgroupEvidence(cell, selected); err != nil {
			return nil, err
		}

		out = append(out, *cell)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}

		if out[i].BlockID != out[j].BlockID {
			return out[i].BlockID < out[j].BlockID
		}

		return out[i].CellID < out[j].CellID
	})

	if !synthetic {
		if err := validateEvidenceCells(out, phase, false); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func collectCellCgroupEvidence(cell *Cell, selected []map[string]string) error {
	if len(selected) == 0 {
		return errors.New("cell missing cgroup evidence")
	}

	values := map[string]map[string]float64{}

	for _, r := range selected {
		recordCgroupParameter(cell, r)

		if r["key"] == valueCpuMaxQuota && r[valueField] == "max" {
			continue
		}

		v, e := numeric(r[valueField])
		if e != nil {
			return e
		}

		if values[r["key"]] == nil {
			values[r["key"]] = map[string]float64{}
		}

		if _, ok := values[r["key"]][r["window"]]; ok {
			return errors.New("duplicate cgroup sample")
		}

		values[r["key"]][r["window"]] = v
	}

	if err := collectCgroupDeltas(cell, values); err != nil {
		return err
	}

	if err := summarize(cell); err != nil {
		return err
	}

	return nil
}

func recordCgroupParameter(cell *Cell, r map[string]string) {
	if (r["key"] == valueCpuWeight || r["key"] == valueCpuMaxQuota || r["key"] == cpuMaxPeriodField) &&
		(r["window"] == "start" || r["window"] == "end") {
		cell.CgroupParameters[r["key"]] = r[valueField]
	}
}

func loadJoinedEvidence(
	blocks, metrics, cgroups io.Reader,
	phase string,
	synthetic bool,
) (cgroupRows []map[string]string, joinedCells map[key]*Cell, loadErr error) {
	b, e := read(
		blocks,
		[]string{
			valueProtocol,
			fieldRunId,
			blockIDField,
			valueCellId,
			fieldPhase,
			"status",
			valueWorkload,
			valuePolicy,
			valueCondition,
		},
		synthetic,
	)
	if e != nil {
		return nil, nil, e
	}

	m, e := read(
		metrics,
		[]string{valueProtocol, fieldRunId, blockIDField, valueCellId, "metric", "timestamp", valueField},
		synthetic,
	)
	if e != nil {
		return nil, nil, e
	}

	c, e := read(
		cgroups,
		[]string{valueProtocol, fieldRunId, blockIDField, valueCellId, "level", "window", "key", valueField},
		synthetic,
	)
	if e != nil {
		return nil, nil, e
	}

	for _, rows := range [][]map[string]string{m, c} {
		for _, row := range rows {
			if sourcePhase, present := row[fieldPhase]; present && sourcePhase != phase {
				return nil, nil, errors.New("evidence phase does not match analysis")
			}
		}
	}

	cells := map[key]*Cell{}
	if err := collectCompletedCells(phase, synthetic, b, cells); err != nil {
		return nil, nil, err
	}

	if err := collectLatestMetrics(m, cells); err != nil {
		return nil, nil, err
	}

	return c, cells, nil
}

func collectCompletedCells(phase string, synthetic bool, b []map[string]string, cells map[key]*Cell) error {
	for _, r := range b {
		k := rowKey(r)
		if k.run == "" || k.block == "" || k.cell == "" || cells[k] != nil || r[fieldPhase] != phase ||
			r["status"] != statusComplete {
			return errors.New("invalid, duplicate or incomplete cell")
		}

		cells[k] = &Cell{
			RunID:            k.run,
			Phase:            phase,
			BlockID:          k.block,
			CellID:           k.cell,
			Workload:         r[valueWorkload],
			Policy:           r[valuePolicy],
			Condition:        r[valueCondition],
			Metrics:          map[string]float64{},
			CgroupDeltas:     map[string]float64{},
			CgroupParameters: map[string]string{},
			Synthetic:        synthetic,
		}
	}

	return nil
}

func collectLatestMetrics(m []map[string]string, cells map[key]*Cell) error {
	times := map[key]map[string]string{}

	for _, r := range m {
		k := rowKey(r)

		cell := cells[k]
		if cell == nil || r["metric"] == "" {
			return errors.New("metric references unknown cell")
		}

		v, e := numeric(r[valueField])
		if e != nil {
			return e
		}

		if times[k] == nil {
			times[k] = map[string]string{}
		}

		old, ok := times[k][r["metric"]]
		if !ok || r["timestamp"] >= old {
			times[k][r["metric"]] = r["timestamp"]
			cell.Metrics[r["metric"]] = v
		}
	}

	return nil
}

func collectCgroupDeltas(cell *Cell, values map[string]map[string]float64) error {
	for name, w := range values {
		if v, ok := w["measurement_delta"]; ok {
			cell.CgroupDeltas[name] = v
			continue
		}

		start, haveStart := w["start"]

		end, haveEnd := w["end"]
		if haveStart && haveEnd {
			if end < start && name != valueCpuWeight && name != valueCpuMaxQuota && name != cpuMaxPeriodField {
				return errors.New("counter reset")
			}

			if end >= start {
				cell.CgroupDeltas[name] = end - start
			}
		}
	}

	return nil
}
