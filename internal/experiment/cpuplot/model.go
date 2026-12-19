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

	if err := validateSummaryBasics(&s); err != nil {
		return s, err
	}

	if err := validateSummaryCells(&s); err != nil {
		return s, err
	}

	if err := validateSummaryTraceGroups(&s); err != nil {
		return s, err
	}

	if err := validateSummaryOptionalGroups(&s); err != nil {
		return s, err
	}

	return s, nil
}

func validateSummaryBasics(s *Summary) error {
	if s.Phase != "" && s.Phase != "pilot" && s.Phase != "confirmatory" {
		return errors.New("unsupported phase")
	}

	if len(s.Cells) > 10000 || len(s.TraceRows) > 1000000 || len(s.Traces) > 1000000 {
		return errors.New("too many observations")
	}

	if len(s.TraceRows) > 0 && len(s.Traces) > 0 {
		return errors.New("ambiguous trace inputs")
	}

	return nil
}

type summaryCellValidator struct {
	workloads, policies       map[string]bool
	seen                      map[string]bool
	totalLatency, totalParams int
}

func validateSummaryCells(s *Summary) error {
	v := &summaryCellValidator{
		workloads: map[string]bool{},
		policies:  map[string]bool{},
		seen:      map[string]bool{},
	}
	for i := range s.Cells {
		if err := v.validateCell(&s.Cells[i]); err != nil {
			return err
		}
	}

	return nil
}

func (v *summaryCellValidator) validateCell(c *Cell) error {
	if err := validateCellIdentityPresent(c); err != nil {
		return err
	}

	if !validCellIdentityFields(c) {
		return errors.New("invalid cell identity")
	}

	v.workloads[c.Workload] = true
	v.policies[c.Policy+"\x00"+c.Condition] = true
	v.totalLatency += len(c.LatencySamples)

	v.totalParams += len(c.Params)
	if !v.withinSummaryLimits(c) {
		return errors.New("plot dimensions exceed limits")
	}

	if err := validateCellParams(c); err != nil {
		return err
	}

	if err := v.recordCellIdentity(c); err != nil {
		return err
	}

	if err := validateCellMeasurements(c); err != nil {
		return err
	}

	return validateCellLatencySamples(c)
}

func validateCellIdentityPresent(c *Cell) error {
	if c.CellID == "" || c.Workload == "" || c.Policy == "" || c.Condition == "" || c.BlockID == "" {
		return errors.New("missing cell identity")
	}

	return nil
}

func validCellIdentityFields(c *Cell) bool {
	for _, v := range []string{c.RunID, c.BlockID, c.CellID, c.Workload, c.Policy, c.Condition} {
		if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return false
		}
	}

	return true
}

func (v *summaryCellValidator) withinSummaryLimits(c *Cell) bool {
	return len(v.workloads) <= 4 && len(v.policies) <= 20 && len(c.Params) <= 64 &&
		v.totalParams <= 10000 && len(c.LatencySamples) <= 100000 && v.totalLatency <= 1000000
}

func validateCellParams(c *Cell) error {
	for k, v := range c.Params {
		if err := validateCellParam(k, v); err != nil {
			return err
		}
	}

	return nil
}

func validateCellParam(key string, value any) error {
	if key == "" || len(key) > 1024 || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return errors.New("invalid parameter name")
	}

	switch x := value.(type) {
	case string:
		if len(x) > 1024 || strings.IndexFunc(x, unicode.IsControl) >= 0 {
			return errors.New("invalid parameter value")
		}
	case float64, bool, nil:
	default:
		return errors.New("unsupported parameter value")
	}

	return nil
}

func (v *summaryCellValidator) recordCellIdentity(c *Cell) error {
	key := c.RunID + "\x00" + c.BlockID + "\x00" + c.CellID
	if v.seen[key] {
		return errors.New("duplicate cell identity")
	}

	v.seen[key] = true

	return nil
}

func validateCellMeasurements(c *Cell) error {
	for _, v := range []*float64{c.Throughput, c.CPUUsage, c.ThrottleSeconds} {
		if v != nil && (*v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0)) {
			return errors.New("invalid measurement")
		}
	}

	if c.ThrottleRatio != nil && (*c.ThrottleRatio < 0 || *c.ThrottleRatio > 1 || math.IsNaN(*c.ThrottleRatio)) {
		return errors.New("invalid throttled ratio")
	}

	return nil
}

func validateCellLatencySamples(c *Cell) error {
	for _, v := range c.LatencySamples {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("invalid latency sample")
		}
	}

	return nil
}

func validateSummaryTraceGroups(s *Summary) error {
	for _, group := range [][]Trace{s.TraceRows, s.Traces} {
		for _, r := range group {
			if err := validateSummaryTrace(r); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateSummaryTrace(r Trace) error {
	for _, v := range []string{r.RunID, r.BlockID, r.BlockIDAlt, r.CellID, r.Event} {
		if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return errors.New("invalid trace identity")
		}
	}

	if r.BlockID != "" && r.BlockIDAlt != "" && r.BlockID != r.BlockIDAlt {
		return errors.New("ambiguous trace block")
	}

	return nil
}

func validateSummaryOptionalGroups(s *Summary) error {
	for _, group := range [][]OptionalRow{s.CgroupMode, s.BaseSlice, s.SchedExt} {
		if len(group) > 10000 {
			return errors.New("too many optional rows")
		}

		for _, r := range group {
			if err := validateSummaryOptionalRow(r); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateSummaryOptionalRow(r OptionalRow) error {
	for _, v := range []string{r.Label, r.Mode, r.Scheduler} {
		if len(v) > 1024 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return errors.New("invalid optional label")
		}
	}

	if r.Value != nil && (*r.Value < 0 || math.IsNaN(*r.Value) || math.IsInf(*r.Value, 0)) {
		return errors.New("invalid optional value")
	}

	return nil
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
