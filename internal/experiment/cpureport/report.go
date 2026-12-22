package cpureport

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

type ReportCell struct {
	BlockID        string                     `json:"block_id"`
	Workload       string                     `json:"workload"`
	Policy         string                     `json:"policy"`
	Condition      string                     `json:"condition"`
	CPUUsage       *float64                   `json:"cpu_usage_seconds"`
	ThrottledRatio *float64                   `json:"throttled_period_ratio"`
	ThrottledTime  *float64                   `json:"throttled_time_seconds"`
	Parameters     map[string]json.RawMessage `json:"cgroup_parameters"`
	Metrics        map[string]json.RawMessage `json:"metrics"`
}
type ReportContrast struct {
	Family   string   `json:"family"`
	Workload string   `json:"workload"`
	Metric   string   `json:"metric"`
	Decision string   `json:"decision"`
	Estimate *float64 `json:"estimate"`
	Low      *float64 `json:"ci_low"`
	High     *float64 `json:"ci_high"`
	Paired   []string `json:"paired_blocks"`
}
type ReportTrace struct {
	CellID  string   `json:"cell_id"`
	Event   string   `json:"event"`
	Latency *float64 `json:"latency_ns"`
}
type ReportSummary struct {
	Phase     string           `json:"phase"`
	Synthetic bool             `json:"synthetic"`
	Cells     []ReportCell     `json:"cells"`
	Contrasts []ReportContrast `json:"contrasts"`
	Traces    []ReportTrace    `json:"trace_rows"`
}
type ReportOptions struct {
	SummaryText, Gates, DataPath string
	Environment                  map[string]json.RawMessage
	SampleSize                   struct {
		Scenarios []struct {
			Required *int `json:"required_blocks"`
		} `json:"scenarios"`
	}
	Mapping []map[string]json.RawMessage
	Figures []string
}

// Render reports supplied summaries without treating them as authenticated evidence.
func Render(s ReportSummary, o ReportOptions) (string, error) {
	if s.Phase == "" {
		s.Phase = "confirmatory"
	}

	if s.Phase != modePilot && s.Phase != "confirmatory" {
		return "", errors.New("unsupported report phase")
	}

	if len(s.Cells) == 0 {
		return "# CPU-limits results: NOT MEASURED\n\nNo complete cells are available. See GATES.md for gate status. Missing observations are not zero.\n", nil
	}

	var out strings.Builder
	if err := writeCampaignCoverage(s, &o, &out); err != nil {
		return "", err
	}

	writeSuppliedSummary(&o, &out)
	out.WriteString(
		"\n## Paired estimates\n\n| family | workload | metric | reported label | estimate | 95% interval | paired blocks |\n|---|---|---|---|---:|---|---:|\n",
	)

	number := formatReportNumber
	if err := writeContrastTable(s, &out, number); err != nil {
		return "", err
	}

	writeCgroupMapping(&o, &out)
	writeSampleSizeSummary(&o, &out)

	if err := writeTraceAndFigures(s, &o, &out); err != nil {
		return "", err
	}

	out.WriteString(
		"\n## Limitations\n\n- Missing cells and contrasts are not filled.\n- The report does not verify provenance, measurement admission, ownership or cleanup.\n",
	)

	if s.Phase == modePilot {
		out.WriteString("- Pilot estimates do not make a confirmatory result.\n")
	}

	return out.String(), nil
}

func writeSuppliedSummary(o *ReportOptions, out *strings.Builder) {
	if o.SummaryText != "" {
		out.WriteString("\n## Supplied summary\n\n")

		for line := range strings.SplitSeq(strings.TrimSpace(o.SummaryText), "\n") {
			fmt.Fprintf(out, "> %s\n", escape(line))
		}
	}
}

func formatReportNumber(v *float64) (string, error) {
	if v == nil {
		return "not available", nil
	}

	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		return "", errors.New("nonfinite value")
	}

	return fmt.Sprintf("%.6f", *v), nil
}

func writeSampleSizeSummary(o *ReportOptions, out *strings.Builder) {
	if len(o.SampleSize.Scenarios) > 0 {
		maximum := 0
		for _, v := range o.SampleSize.Scenarios {
			if v.Required != nil && *v.Required > maximum {
				maximum = *v.Required
			}
		}

		fmt.Fprintf(out, "\n## Sample size\n\n- Scenarios: %d\n", len(o.SampleSize.Scenarios))

		if maximum > 0 {
			fmt.Fprintf(out, "- Largest reported required block count: %d\n", maximum)
		}
	}
}

func writeCgroupMapping(o *ReportOptions, out *strings.Builder) {
	if len(o.Mapping) > 0 {
		out.WriteString(
			"\n## Cgroup mapping\n\n| workload | policy | request (m) | limit (m) | pod weight | pod max | container weight | container max |\n|---|---|---:|---:|---|---|---|---|\n",
		)

		fields := []string{
			"workload",
			"policy",
			"request_millicores",
			"limit_millicores",
			"pod_cpu_weight",
			"pod_cpu_max",
			"container_cpu_weight",
			"container_cpu_max",
		}

		for _, row := range o.Mapping {
			out.WriteString("|")

			for _, field := range fields {
				val := "not recorded"

				if raw, ok := row[field]; ok {
					var str string
					if json.Unmarshal(raw, &str) == nil {
						val = str
					} else {
						val = string(raw)
					}
				}

				fmt.Fprintf(out, " %s |", escape(val))
			}

			out.WriteByte('\n')
		}
	}
}

func writeTraceAndFigures(s ReportSummary, o *ReportOptions, out *strings.Builder) error {
	if len(s.Traces) > 0 {
		delays, cells, delaysErr := collectTraceDelays(s)
		if delaysErr != nil {
			return delaysErr
		}

		fmt.Fprintf(
			out,
			"\n## Trace evidence\n\n- Trace rows: %d\n- Trace cells: %d\n- Trace evidence covers bounded slices only.\n",
			len(s.Traces),
			len(cells),
		)

		if len(cells) > 0 {
			names := make([]string, 0, len(cells))
			for name := range cells {
				names = append(names, name)
			}

			sort.Strings(names)
			out.WriteString("- Trace cell IDs: ")

			for i, name := range names {
				if i > 0 {
					out.WriteString(", ")
				}

				out.WriteString(escape(name))
			}

			out.WriteByte('\n')
		}

		if len(delays) > 0 {
			sort.Float64s(delays)
			idx := int(math.RoundToEven(.99 * float64(len(delays)-1)))
			fmt.Fprintf(out, "- Run-queue delay p50/p99: %.3f / %.3f ms\n", delays[len(delays)/2]/1e6, delays[idx]/1e6)
		}
	}

	if len(o.Figures) > 0 {
		names := append([]string(nil), o.Figures...)
		sort.Strings(names)
		out.WriteString("\n## Figures\n\n")

		for _, name := range names {
			fmt.Fprintf(out, "- %s\n", escape(name))
		}
	}

	return nil
}

func writeContrastTable(s ReportSummary, out *strings.Builder, number func(v *float64) (string, error)) error {
	for _, c := range s.Contrasts {
		if s.Phase == modePilot && c.Decision != "pilot descriptive" && c.Decision != "incomplete" {
			return errors.New("confirmatory decision in pilot")
		}

		e, err := number(c.Estimate)
		if err != nil {
			return err
		}

		lo, err := number(c.Low)
		if err != nil {
			return err
		}

		hi, err := number(c.High)
		if err != nil {
			return err
		}

		fmt.Fprintf(
			out,
			"| %s | %s | %s | %s | %s | %s to %s | %d |\n",
			escape(c.Family),
			escape(c.Workload),
			escape(c.Metric),
			escape(c.Decision),
			e,
			lo,
			hi,
			len(c.Paired),
		)
	}

	if s.Phase == modePilot {
		if err := writePilotWorkloads(out, s.Cells); err != nil {
			return err
		}
	}

	return nil
}

func writeCampaignCoverage(s ReportSummary, o *ReportOptions, out *strings.Builder) error {
	switch {
	case s.Synthetic:
		out.WriteString("# CPU-limits results: SYNTHETIC\n\nSynthetic data are not measurements.\n")
	case s.Phase == modePilot:
		out.WriteString("# CPU-limits pilot descriptive results\n\nUNQUALIFIED: pilot descriptive, not confirmatory.\n")
	default:
		out.WriteString("# CPU-limits results: UNQUALIFIED\n\nProvenance and admission are not established by this report.\n")
	}

	blocks := map[string]bool{}

	for _, c := range s.Cells {
		if c.BlockID == "" {
			return errors.New("cell missing block ID")
		}

		blocks[c.BlockID] = true
	}

	fmt.Fprintf(
		out,
		"\n## Campaign coverage\n\n- Complete cells: %d\n- Blocks represented: %d\n- Data: %s\n",
		len(s.Cells),
		len(blocks),
		escape(o.DataPath),
	)

	if o.Gates != "" {
		out.WriteString("\n## Supplied gates\n\n")

		for line := range strings.SplitSeq(strings.TrimSpace(o.Gates), "\n") {
			fmt.Fprintf(out, "> %s\n", escape(line))
		}
	}

	if len(o.Environment) > 0 {
		out.WriteString("\n## Environment\n\n")

		keys := make([]string, 0, len(o.Environment))
		for k := range o.Environment {
			keys = append(keys, k)
		}

		sort.Strings(keys)

		for _, k := range keys {
			fmt.Fprintf(out, "- %s: %s\n", escape(k), escape(string(o.Environment[k])))
		}
	}

	return nil
}

func collectTraceDelays(s ReportSummary) (delays []float64, cells map[string]bool, err error) {
	delays = []float64{}
	cells = map[string]bool{}

	for _, t := range s.Traces {
		if t.CellID != "" {
			cells[t.CellID] = true
		}

		if t.Event == "runqueue_delay" && t.Latency != nil {
			if math.IsNaN(*t.Latency) || math.IsInf(*t.Latency, 0) || *t.Latency < 0 {
				return nil, nil, errors.New("invalid trace latency")
			}

			delays = append(delays, *t.Latency)
		}
	}

	return delays, cells, nil
}
