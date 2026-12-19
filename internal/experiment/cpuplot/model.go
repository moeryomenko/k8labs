// Package cpuplot renders unqualified CPU-limits summaries as descriptive SVGs.
package cpuplot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type Cell struct {
	RunID           string         `json:"run_id"`
	BlockID         string         `json:"block_id"`
	CellID          string         `json:"cell_id"`
	Workload        string         `json:"workload"`
	Policy          string         `json:"policy"`
	Condition       string         `json:"condition"`
	Throughput      *float64       `json:"throughput"`
	CPUUsage        *float64       `json:"cpu_usage_seconds"`
	ThrottleRatio   *float64       `json:"throttled_period_ratio"`
	ThrottleSeconds *float64       `json:"throttled_time_seconds"`
	LatencySamples  []float64      `json:"latency_samples_ms"`
	Params          map[string]any `json:"cgroup_parameters"`
}
type Trace struct {
	RunID      string  `json:"run_id"`
	BlockID    string  `json:"block"`
	BlockIDAlt string  `json:"block_id"`
	CellID     string  `json:"cell_id"`
	Event      string  `json:"event"`
	Timestamp  *uint64 `json:"ts_ns"`
	Latency    *uint64 `json:"latency_ns"`
}
type OptionalRow struct {
	Label     string   `json:"label"`
	Mode      string   `json:"mode"`
	Scheduler string   `json:"scheduler"`
	Value     *float64 `json:"value"`
}
type Summary struct {
	Phase      string        `json:"phase"`
	Synthetic  bool          `json:"synthetic"`
	Cells      []Cell        `json:"cells"`
	TraceRows  []Trace       `json:"trace_rows"`
	Traces     []Trace       `json:"traces"`
	CgroupMode []OptionalRow `json:"cgroup_mode"`
	BaseSlice  []OptionalRow `json:"base_slice"`
	SchedExt   []OptionalRow `json:"sched_ext"`
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case string:
		n, e := strconv.ParseFloat(x, 64)
		return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	}
	return 0, false
}

func parse(raw []byte) (Summary, error) {
	var s Summary
	if err := evidencefile.ValidateJSON(raw, 32<<20); err != nil {
		return s, err
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return s, errors.New("summary must be an object")
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, err
	}
	if s.Phase != "" && s.Phase != "pilot" && s.Phase != "confirmatory" {
		return s, errors.New("unsupported phase")
	}
	if len(s.Cells) > 10000 || len(s.TraceRows) > 1000000 || len(s.Traces) > 1000000 {
		return s, errors.New("too many observations")
	}
	if len(s.TraceRows) > 0 && len(s.Traces) > 0 {
		return s, errors.New("ambiguous trace inputs")
	}
	seen := map[string]bool{}
	workloads, policies := map[string]bool{}, map[string]bool{}
	totalLatency, totalParams := 0, 0
	for i := range s.Cells {
		c := &s.Cells[i]
		if c.CellID == "" || c.Workload == "" || c.Policy == "" || c.Condition == "" || c.BlockID == "" {
			return s, errors.New("missing cell identity")
		}
		for _, v := range []string{c.RunID, c.BlockID, c.CellID, c.Workload, c.Policy, c.Condition} {
			if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return s, errors.New("invalid cell identity")
			}
		}
		workloads[c.Workload] = true
		policies[c.Policy+"\x00"+c.Condition] = true
		totalLatency += len(c.LatencySamples)
		totalParams += len(c.Params)
		if len(workloads) > 4 || len(policies) > 20 || len(c.Params) > 64 || totalParams > 10000 ||
			len(c.LatencySamples) > 100000 ||
			totalLatency > 1000000 {
			return s, errors.New("plot dimensions exceed limits")
		}
		for k, v := range c.Params {
			if k == "" || len(k) > 1024 || strings.IndexFunc(k, unicode.IsControl) >= 0 {
				return s, errors.New("invalid parameter name")
			}
			switch x := v.(type) {
			case string:
				if len(x) > 1024 || strings.IndexFunc(x, unicode.IsControl) >= 0 {
					return s, errors.New("invalid parameter value")
				}
			case float64, bool, nil:
			default:
				return s, errors.New("unsupported parameter value")
			}
		}
		key := c.RunID + "\x00" + c.BlockID + "\x00" + c.CellID
		if seen[key] {
			return s, errors.New("duplicate cell identity")
		}
		seen[key] = true
		for _, v := range []*float64{c.Throughput, c.CPUUsage, c.ThrottleSeconds} {
			if v != nil && (*v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0)) {
				return s, errors.New("invalid measurement")
			}
		}
		if c.ThrottleRatio != nil && (*c.ThrottleRatio < 0 || *c.ThrottleRatio > 1 || math.IsNaN(*c.ThrottleRatio)) {
			return s, errors.New("invalid throttled ratio")
		}
		for _, v := range c.LatencySamples {
			if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				return s, errors.New("invalid latency sample")
			}
		}
	}
	for _, group := range [][]Trace{s.TraceRows, s.Traces} {
		for _, r := range group {
			for _, v := range []string{r.RunID, r.BlockID, r.BlockIDAlt, r.CellID, r.Event} {
				if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
					return s, errors.New("invalid trace identity")
				}
			}
			if r.BlockID != "" && r.BlockIDAlt != "" && r.BlockID != r.BlockIDAlt {
				return s, errors.New("ambiguous trace block")
			}
		}
	}
	for _, group := range [][]OptionalRow{s.CgroupMode, s.BaseSlice, s.SchedExt} {
		if len(group) > 10000 {
			return s, errors.New("too many optional rows")
		}
		for _, r := range group {
			for _, v := range []string{r.Label, r.Mode, r.Scheduler} {
				if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
					return s, errors.New("invalid optional label")
				}
			}
			if r.Value != nil && (*r.Value < 0 || math.IsNaN(*r.Value) || math.IsInf(*r.Value, 0)) {
				return s, errors.New("invalid optional value")
			}
		}
	}
	return s, nil
}

func note(s Summary) string {
	if s.Synthetic {
		return "UNQUALIFIED INPUT: synthetic declared; no live evidence"
	}
	if s.Phase == "pilot" {
		return "UNQUALIFIED INPUT: pilot descriptive only"
	}
	return "UNQUALIFIED INPUT: identity, coverage and admission not verified"
}

func text(v any) string {
	if v == nil {
		return "unavailable"
	}
	return fmt.Sprint(v)
}
