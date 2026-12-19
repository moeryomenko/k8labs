// sched-core-modes-analysis produces offline, non-confirmatory matrix reports.
package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis/modes"
	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
)

type metadata struct {
	RunID     string   `json:"run_id"`
	Node      string   `json:"node"`
	Kernel    string   `json:"kernel"`
	CPUs      int      `json:"cpus"`
	Reps      int      `json:"reps"`
	Rows      int      `json:"rows"`
	Modes     []string `json:"modes"`
	Scenarios []string `json:"scenarios"`
	Duration  *float64 `json:"duration_s"`
	Warmup    *float64 `json:"warmup_s"`
	Original  string   `json:"original_mode"`
	Restored  string   `json:"restored_mode"`
}

func writeCSV[T any](path string, rows []T) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
	}()

	if len(rows) == 0 {
		return nil
	}

	w := csv.NewWriter(f)
	w.UseCRLF = true
	typ := reflect.TypeOf(rows[0])

	header := jsonFieldNames(typ)
	if err := w.Write(header); err != nil {
		return err
	}

	for _, r := range rows {
		if err := w.Write(csvRecord(reflect.ValueOf(r), len(header))); err != nil {
			return err
		}
	}

	w.Flush()

	return w.Error()
}

func jsonFieldNames(typ reflect.Type) []string {
	header := make([]string, typ.NumField())
	for i := range header {
		header[i] = strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
	}

	return header
}

func csvRecord(v reflect.Value, fields int) []string {
	record := make([]string, fields)
	for i := range record {
		record[i] = formatCSVField(v.Field(i))
	}

	return record
}

func formatCSVField(x reflect.Value) string {
	if x.Kind() == reflect.Pointer {
		if x.IsNil() {
			return ""
		}

		x = x.Elem()
	}

	switch x.Kind() {
	case reflect.String:
		return x.String()
	case reflect.Int:
		return strconv.FormatInt(x.Int(), 10)
	case reflect.Float64:
		return strconv.FormatFloat(x.Float(), 102, -1, 64)
	default:
		return ""
	}
}

func historicalRows[T any](rows []T) ([]map[string]any, error) {
	raw, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}

	var result []map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}

	if result == nil {
		result = []map[string]any{}
	}

	for _, row := range result {
		for key, value := range row {
			if value == nil {
				row[key] = ""
			}
		}
	}

	return result, nil
}

func report(m metadata, r modes.Result, only string) string {
	descriptions := scenarios.ModeSummaries()

	var b strings.Builder
	fmt.Fprintln(&b, "# cgroup_mode workload impact")
	fmt.Fprintln(&b, "\nOffline historical input; provenance unverified. No campaign verdict.")
	fmt.Fprintf(
		&b,
		"\n- Run: `%s`\n- Node: `%s` kernel `%s`\n- CPUs: %d, repetitions: %d, measurement window: %g s, warmup: %g s\n- Mode before/after: `%s` / `%s`\n",
		m.RunID,
		m.Node,
		m.Kernel,
		m.CPUs,
		m.Reps,
		*m.Duration,
		*m.Warmup,
		m.Original,
		m.Restored,
	)
	fmt.Fprintln(&b, "\n## Mode semantics\n\n| mode | model |\n|---|---|")

	for _, name := range m.Modes {
		if only == "" || only == name {
			fmt.Fprintf(&b, "| `%s` | %s |\n", name, descriptions[name])
		}
	}

	for _, sc := range m.Scenarios {
		fmt.Fprintf(
			&b,
			"\n## %s\n\nThe model assumes full concurrency; model deltas are references, not verdicts.\n\n| mode | group | weight | threads | share mean %% | share sd %% | expected %% | delta pp | per-task %% | relative to smp |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---:|\n",
			sc,
		)
		writeScenarioShares(&r, only, &b, sc)
		writeQoSSplit(&r, only, &b, sc)
		fmt.Fprintln(
			&b,
			"\n| mode | group | metric | mean | sd | n | unit | expected | delta | note |\n|---|---|---|---:|---:|---:|---|---:|---:|---|",
		)
		writeScenarioMetrics(&r, only, &b, sc)
	}

	fmt.Fprintln(
		&b,
		"\n## Findings\n\nThese descriptions are computed from the supplied rows and are not statistical verdicts.",
	)
	writeScenarioFindings(&m, &r, only, &b)

	return b.String()
}

func writeScenarioMetrics(r *modes.Result, only string, b *strings.Builder, sc string) {
	for i := range r.Metrics {
		v := &r.Metrics[i]
		if v.Scenario != sc || (only != "" && v.Mode != only) {
			continue
		}

		expected, delta := "", ""
		if v.Expected != nil {
			expected = fmt.Sprint(*v.Expected)
		}

		if v.Delta != nil {
			delta = fmt.Sprint(*v.Delta)
		}

		fmt.Fprintf(
			b,
			"| %s | %s | %s | %g | %g | %d | %s | %s | %s | %s |\n",
			v.Mode,
			v.Group,
			v.Metric,
			v.Mean,
			v.SD,
			v.N,
			v.Unit,
			expected,
			delta,
			strings.ReplaceAll(v.Note, "|", "\\|"),
		)
	}
}

func writeQoSSplit(r *modes.Result, only string, b *strings.Builder, sc string) {
	if sc == "qos_nested" && len(r.Pods) > 0 {
		fmt.Fprintln(
			b,
			"\n### QoS and pod split\n\n| mode | parent | child | within parent % | sd % | machine % | n |\n|---|---|---|---:|---:|---:|---:|",
		)

		for _, v := range r.Pods {
			if v.Scenario == sc && (only == "" || v.Mode == only) {
				fmt.Fprintf(
					b,
					"| %s | %s | %s | %.2f | %.2f | %.2f | %d |\n",
					v.Mode,
					v.Parent,
					v.Child,
					v.MeanPct,
					v.SDPct,
					v.MachinePct,
					v.N,
				)
			}
		}
	}

	switch sc {
	case "latency":
		fmt.Fprintln(b, "\n### Wakeup latency and related metrics")
	case "quota":
		fmt.Fprintln(b, "\n### Quota enforcement and related metrics")
	default:
		fmt.Fprintln(b, "\n### Detailed metrics")
	}
}

func writeScenarioShares(r *modes.Result, only string, b *strings.Builder, sc string) {
	for i := range r.Shares {
		v := &r.Shares[i]
		if v.Scenario != sc || (only != "" && v.Mode != only) {
			continue
		}

		expected, delta, relative := "", "", ""
		if v.ExpectedPct != nil {
			expected = fmt.Sprintf("%.2f", *v.ExpectedPct)
		}

		if v.RelativeToSMP != nil {
			relative = fmt.Sprintf("%.4f", *v.RelativeToSMP)
		}

		if v.DeltaPP != nil {
			delta = fmt.Sprintf("%+.2f", *v.DeltaPP)
		}

		fmt.Fprintf(
			b,
			"| %s | %s | %d | %d | %.2f | %.2f | %s | %s | %.2f | %s |\n",
			v.Mode,
			v.Group,
			v.Weight,
			v.Threads,
			v.ShareMeanPct,
			v.ShareSDPct,
			expected,
			delta,
			v.PerTaskMeanPct,
			relative,
		)
	}
}

func writeScenarioFindings(m *metadata, r *modes.Result, only string, b *strings.Builder) {
	for _, scenario := range m.Scenarios {
		var best *modes.Share

		for i := range r.Shares {
			v := &r.Shares[i]
			if v.Scenario != scenario || (only != "" && v.Mode != only) {
				continue
			}

			if best == nil || v.ShareMeanPct > best.ShareMeanPct {
				best = v
			}
		}

		if best != nil {
			fmt.Fprintf(
				b,
				"- `%s`: the highest reported group share is %.2f%% for `%s` under `%s`.\n",
				scenario,
				best.ShareMeanPct,
				best.Group,
				best.Mode,
			)
		}
	}
}

func run(matrix, meta, output string) error {
	info, mr, br, e := loadModesInput(matrix, meta)
	if e != nil {
		return e
	}

	rows, parsed, e := modes.Parse(mr, br)
	if e != nil {
		return e
	}

	result, e := modes.Analyze(rows, parsed)
	if e != nil {
		return e
	}

	result.Synthetic = false
	result.Scope = "historical-unverified"
	result.CampaignEligible = false

	return writeModesOutputs(output, info, result)
}

func loadModesInput(
	matrix, meta string,
) (resultInfo metadata, matrixData, metaData []byte, resultErr error) {
	mr, e := os.ReadFile(matrix)
	if e != nil {
		return metadata{}, nil, nil, e
	}

	br, e := os.ReadFile(meta)
	if e != nil {
		return metadata{}, nil, nil, e
	}

	var info metadata
	if e := json.Unmarshal(br, &info); e != nil {
		return metadata{}, nil, nil, e
	}

	if !validModesMetadata(&info) {
		return metadata{}, nil, nil, errors.New("missing run metadata")
	}

	return info, mr, br, nil
}

func validModesMetadata(info *metadata) bool {
	return info.RunID != "" && info.Node != "" && info.Kernel != "" && info.Duration != nil && info.Warmup != nil
}

func writeModesOutputs(output string, info metadata, result modes.Result) error {
	if e := os.MkdirAll(output, 0o755); e != nil {
		return e
	}

	if e := writeModesCSVs(output, result); e != nil {
		return e
	}

	summary, e := modesSummary(info, result)
	if e != nil {
		return e
	}

	raw, e := json.MarshalIndent(summary, "", "  ")
	if e != nil {
		return e
	}

	if e := os.WriteFile(filepath.Join(output, "summary.json"), append(raw, 10), 0o600); e != nil {
		return e
	}

	return writeModesReports(output, info, result)
}

func writeModesCSVs(output string, result modes.Result) error {
	if e := writeCSV(filepath.Join(output, "shares.csv"), result.Shares); e != nil {
		return e
	}

	if e := writeCSV(filepath.Join(output, "metrics.csv"), result.Metrics); e != nil {
		return e
	}

	if len(result.Pods) > 0 {
		return writeCSV(filepath.Join(output, "pods.csv"), result.Pods)
	}

	return nil
}

func modesSummary(info metadata, result modes.Result) (map[string]any, error) {
	wide, e := historicalRows(result.Shares)
	if e != nil {
		return nil, e
	}

	metrics, e := historicalRows(result.Metrics)
	if e != nil {
		return nil, e
	}

	pods, e := historicalRows(result.Pods)
	if e != nil {
		return nil, e
	}

	return map[string]any{
		"run_id":            info.RunID,
		"node":              info.Node,
		"kernel":            info.Kernel,
		"cpus":              info.CPUs,
		"reps":              info.Reps,
		"duration_s":        info.Duration,
		"warmup_s":          info.Warmup,
		"modes":             info.Modes,
		"scenarios":         info.Scenarios,
		"original_mode":     info.Original,
		"restored_mode":     info.Restored,
		"mode_summary":      scenarios.ModeSummaries(),
		"wide":              wide,
		"metrics":           metrics,
		"pods":              pods,
		"scope":             result.Scope,
		"campaign_eligible": false,
	}, nil
}

func writeModesReports(output string, info metadata, result modes.Result) error {
	if e := os.WriteFile(filepath.Join(output, "summary.md"), []byte(report(info, result, "")), 0o600); e != nil {
		return e
	}

	for _, mode := range info.Modes {
		if e := os.WriteFile(filepath.Join(output, "mode-"+mode+".md"), []byte(report(info, result, mode)), 0o600); e != nil {
			return e
		}
	}

	return nil
}

func main() {
	matrix := flag.String("matrix", "", "matrix JSONL")
	meta := flag.String("meta", "", "metadata JSON")
	out := flag.String("output-dir", "", "output directory")

	flag.Parse()

	if *matrix == "" || *meta == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "--matrix, --meta and --output-dir are required")
		os.Exit(2)
	}

	if e := run(*matrix, *meta, *out); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
