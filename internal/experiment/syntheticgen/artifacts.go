package syntheticgen

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	cpu "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

func formattedJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

// CPUArtifacts generates synthetic inputs and runs the actual Go analysis.
// Keys are relative to synthetic/cpu-limits; no reference outputs are read.
func CPUArtifacts() (map[string][]byte, error) {
	result := map[string][]byte{}
	for _, phase := range []string{modePilot, modeConfirmatory} {
		if err := addCPUPhaseArtifacts(result, phase); err != nil {
			return nil, err
		}
	}

	return result, nil
}

func addCPUPhaseArtifacts(result map[string][]byte, phase string) error {
	blocks, cgroups, metrics, err := CPUPhase(phase)
	if err != nil {
		return err
	}

	files := []struct {
		name    string
		columns []string
		rows    []map[string]string
	}{{"blocks.csv", cpuBlockColumns(), blocks}, {"cgroups.csv", cpuCgroupColumns(), cgroups}, {"metrics.csv", cpuMetricColumns(), metrics}}
	for _, f := range files {
		var b bytes.Buffer
		if err := WriteCSV(&b, f.columns, f.rows); err != nil {
			return err
		}

		result[phase+"/"+f.name] = b.Bytes()
	}

	cells, err := cpu.JoinPhase(
		bytes.NewReader(result[phase+"/blocks.csv"]),
		bytes.NewReader(result[phase+"/metrics.csv"]),
		bytes.NewReader(result[phase+"/cgroups.csv"]),
		phase,
	)
	if err != nil {
		return err
	}

	if phase == modePilot {
		s, e := cpu.SampleSizes(cells)
		if e != nil {
			return e
		}

		result["sample-size.json"], err = formattedJSON(cpu.ExportSizing(s))
	} else {
		contrasts, e := cpu.Analyze(cells)
		if e != nil {
			return e
		}

		result["analysis/summary.json"], err = formattedJSON(cpu.ExportSummary(cells, contrasts))
		if err == nil {
			var csv bytes.Buffer

			err = cpu.WriteSummaryCSV(&csv, cells)
			result["analysis/summary.csv"] = csv.Bytes()
		}
	}

	if err != nil {
		return err
	}

	return nil
}

// LinuxArtifact generates synthetic factorial inputs and uses the Go analyzer.
func LinuxArtifact(injected, full bool) ([]byte, error) {
	rows := LinuxRows(injected, full)

	parsed := make([]analysis.FactorialRow, 0, len(rows))
	for _, r := range rows {
		parsed = append(
			parsed,
			analysis.FactorialRow{
				Block:     r[fieldBlockId],
				Workload:  r[valueWorkload],
				Metric:    r[fieldMetric],
				Scheduler: r["scheduler"],
				Policy:    r[valuePolicy],
				Direction: r["direction"],
				Value:     r[valueKey],
			},
		)
	}

	out, err := analysis.AnalyzeFactorial(parsed)
	if err != nil {
		return nil, fmt.Errorf("synthetic factorial analysis: %w", err)
	}

	value := map[string]any{
		modeSynthetic: true,
		"rows":        rows,
		"expected":    map[string]any{"verdicts": out.Verdicts, "skipped": out.Skipped},
	}
	if full {
		value["extension"] = "12 blocks and both throttling metrics"
	}

	return formattedJSON(value)
}
