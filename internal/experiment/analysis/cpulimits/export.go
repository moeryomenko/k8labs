package cpulimits

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// ExportSummary emits the versioned historical synthetic compatibility shape.
func ExportSummary(cells []Cell, contrasts []Contrast) map[string]any {
	rows := make([]any, 0, len(cells))
	for i := range cells {
		c := &cells[i]

		metrics := map[string]any{syntheticField: true}
		for k, v := range c.Metrics {
			metrics[k] = v
		}

		params := map[string]any{syntheticField: true}
		for k, v := range c.CgroupParameters {
			params[k] = v
		}

		rows = append(
			rows,
			map[string]any{
				blockIDField:               c.BlockID,
				valueCellId:                c.CellID,
				valueWorkload:              c.Workload,
				valuePolicy:                c.Policy,
				valueCondition:             c.Condition,
				"cpu_usage_seconds":        c.CPUUsage,
				"quota_utilization":        c.QuotaUtilization,
				throttledPeriodRatioMetric: c.ThrottledRatio,
				"throttled_time_seconds":   c.ThrottledTime,
				"psi_some_seconds":         c.PSISome,
				"psi_full_seconds":         c.PSIFull,
				throughputMetric:           c.Throughput,
				latencyP99Metric:           c.Latency,
				"metrics":                  metrics,
				"cgroup_parameters":        params,
				syntheticField:             true,
			},
		)
	}

	results := make([]any, 0, len(contrasts))
	for i := range contrasts {
		c := &contrasts[i]
		b, _ := json.Marshal(c)
		m := map[string]any{}
		_ = json.Unmarshal(b, &m)

		m[syntheticField] = true
		if c.Estimate != nil {
			m["oriented"] = true
		}

		results = append(results, m)
	}

	return map[string]any{
		valueProtocol:      cpuLimitsSchema,
		fieldPhase:         phaseConfirmatory,
		"cells":            rows,
		"contrasts":        results,
		"incomplete_cells": []any{},
		syntheticField:     true,
	}
}

func ExportSizing(s SizingResult) map[string]any {
	b, _ := json.Marshal(s)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)

	m[syntheticField] = true
	for _, raw := range m["scenarios"].([]any) {
		raw.(map[string]any)[syntheticField] = true
	}

	return m
}

// WriteSummaryCSV emits the historical column order, including synthetic label.
func WriteSummaryCSV(w io.Writer, cells []Cell) error {
	return writeSummaryCSV(w, cells, true)
}

// WriteUnqualifiedSummaryCSV labels each historical row as unqualified.
func WriteUnqualifiedSummaryCSV(w io.Writer, cells []Cell) error {
	return writeSummaryCSV(w, cells, false)
}

func writeSummaryCSV(w io.Writer, cells []Cell, synthetic bool) error {
	writer := csv.NewWriter(w)

	label := syntheticField
	if !synthetic {
		label = "qualification"
	}

	if err := writer.Write([]string{blockIDField, valueCellId, valueWorkload, valuePolicy, valueCondition, "cpu_usage_seconds", "quota_utilization", throttledPeriodRatioMetric, "throttled_time_seconds", "psi_some_seconds", "psi_full_seconds", throughputMetric, latencyP99Metric, "cgroup_parameters", label}); err != nil {
		return err
	}

	number := func(v *float64) string {
		if v == nil {
			return ""
		}

		return strconv.FormatFloat(*v, 'g', -1, 64)
	}

	return writeSummaryRows(cells, synthetic, writer, number)
}

func writeSummaryRows(cells []Cell, synthetic bool, writer *csv.Writer, number func(v *float64) string) error {
	for i := range cells {
		c := &cells[i]

		params := map[string]any{}
		if synthetic {
			params[syntheticField] = true
		}

		for k, v := range c.CgroupParameters {
			params[k] = v
		}

		b, err := json.Marshal(params)
		if err != nil {
			return err
		}

		qualification := "UNQUALIFIED"
		if synthetic {
			qualification = "true"
		}

		row := []string{
			c.BlockID,
			c.CellID,
			c.Workload,
			c.Policy,
			c.Condition,
			number(c.CPUUsage),
			number(c.QuotaUtilization),
			number(c.ThrottledRatio),
			number(c.ThrottledTime),
			number(c.PSISome),
			number(c.PSIFull),
			number(c.Throughput),
			number(c.Latency),
			string(b),
			qualification,
		}
		if err := writer.Write(row); err != nil {
			return err
		}
	}

	writer.Flush()

	if err := writer.Error(); err != nil {
		return fmt.Errorf("write summary CSV: %w", err)
	}

	return nil
}
