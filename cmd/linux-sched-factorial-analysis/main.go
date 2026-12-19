// linux-sched-factorial-analysis reduces historical factorial rows without
// asserting campaign provenance or live eligibility.
package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/sizing"
)

func rows(data []byte) ([]analysis.FactorialRow, error) {
	r := csv.NewReader(bytes.NewReader(data))

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	idx := map[string]int{}
	for i, k := range header {
		if _, ok := idx[k]; ok {
			return nil, fmt.Errorf("duplicate column %s", k)
		}

		idx[k] = i
	}

	for _, k := range []string{"block_id", workloadLabel, fieldMetric, schedulerLabel, "value"} {
		if _, ok := idx[k]; !ok {
			return nil, fmt.Errorf("missing column %s", k)
		}
	}

	out := []analysis.FactorialRow{}

	for {
		a, err := r.Read()
		if err == io.EOF {
			break
		}

		if err != nil {
			return nil, err
		}

		get := func(k string) string {
			if i, ok := idx[k]; ok {
				return strings.TrimSpace(a[i])
			}

			return ""
		}
		out = append(
			out,
			analysis.FactorialRow{
				Block:     get("block_id"),
				Workload:  get(workloadLabel),
				Metric:    get(fieldMetric),
				Scheduler: get(schedulerLabel),
				Policy:    get("policy"),
				Direction: get("direction"),
				Value:     get("value"),
			},
		)
	}

	return out, nil
}
func r6(f float64) float64 { return math.RoundToEven(f*1e6) / 1e6 }
func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-factorial-analysis", flag.ContinueOnError)
	blocks := f.String("blocks", "", "")
	output := f.String("output-dir", "", "")

	sample := f.String("sample-size", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *blocks == "" || *output == "" || f.NArg() != 0 {
		return fmt.Errorf("blocks and output-dir required")
	}

	return executeFactorial(*blocks, *output, *sample, out)
}

func executeFactorial(blocks, output, sample string, out io.Writer) error {
	input, required, samplePath, err := loadFactorialInputs(blocks, sample)
	if err != nil {
		return err
	}

	result, err := analysis.AnalyzeHistoricalFactorial(input, required)
	if err != nil {
		return err
	}

	if len(result.Verdicts) == 0 {
		return fmt.Errorf("no comparable paired blocks")
	}

	values, csvData, err := buildFactorialReport(result)
	if err != nil {
		return err
	}

	summary := map[string]any{
		"schema_version":           2,
		"scope":                    "historical-unverified",
		"control_scheduler":        "eevdf",
		"performance_effect":       .05,
		"throttle_effect":          .1,
		"practical_effect":         .05,
		"descriptive_workloads":    []string{},
		"min_blocks_for_verdict":   3,
		"primary_contrasts":        55,
		"families":                 map[string]int{"scheduler_unlimited": 25, "quota_interaction": 10, "throttling": 20},
		"quota_capable_schedulers": []string{"scx_lavd", "scx_mavd"},
		"policies":                 []string{"unlimited", "limited"},
		"multiplicity":             "holm step-down within each pre-registered family",
		"bootstrap_resamples":      10000,
		"bootstrap_seed":           20261015,
		"power":                    .9,
		"alpha":                    .05,
		"verdicts":                 values,
		"skipped":                  result.Skipped,
	}

	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}

	raw = append(raw, '\n')
	if err := publishFactorial(output, blocks, csvData, raw, samplePath); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d historical-unverified verdicts to %s\n", len(values), output)

	return err
}

func loadFactorialInputs(
	blocks, sample string,
) (resultInput []analysis.FactorialRow, resultRequired map[[2]string]int, resultSamplePath string, resultErr error) {
	data, err := evidencefile.Read(blocks, 16<<20)
	if err != nil {
		return nil, nil, "", err
	}

	input, err := rows(data)
	if err != nil {
		return nil, nil, "", err
	}

	samplePath, err := resolveFactorialSamplePath(blocks, sample)
	if err != nil {
		return nil, nil, "", err
	}

	var sampleData []byte
	if samplePath != "" {
		sampleData, err = evidencefile.Read(samplePath, 4<<20)
		if err != nil {
			return nil, nil, "", err
		}
	}

	required, err := sizing.ParseCounts(sampleData)
	if err != nil {
		return nil, nil, "", err
	}

	return input, required, samplePath, nil
}

func resolveFactorialSamplePath(blocks, sample string) (string, error) {
	if sample != "" {
		return sample, nil
	}

	candidate := filepath.Join(filepath.Dir(filepath.Dir(blocks)), "sample-size.json")
	if _, e := os.Lstat(candidate); e == nil {
		return candidate, nil
	} else if !os.IsNotExist(e) {
		return "", e
	}

	return "", nil
}

func buildFactorialReport(
	result analysis.FactorialResult,
) (reportValues []map[string]any, reportCSV []byte, resultErr error) {
	values := make([]map[string]any, 0, len(result.Verdicts))

	var csvout bytes.Buffer

	w := csv.NewWriter(&csvout)
	_ = w.Write(
		[]string{
			"scope",
			workloadLabel,
			fieldMetric,
			schedulerLabel,
			"blocks",
			"geometric_mean_ratio",
			"ci_low",
			"ci_high",
			"bootstrap_low",
			"bootstrap_high",
			"decision",
			"effect",
			"descriptive",
			"contrast",
			"policy",
			"family",
		},
	)

	for i := range result.Verdicts {
		m, row := factorialVerdictRecord(&result.Verdicts[i])
		values = append(values, m)
		_ = w.Write(row)
	}

	w.Flush()

	if err := w.Error(); err != nil {
		return nil, nil, err
	}

	return values, csvout.Bytes(), nil
}

func factorialVerdictRecord(
	v *analysis.FactorialVerdict,
) (fieldMap map[string]any, csvFields []string) {
	var policy any
	if v.Policy != "" {
		policy = v.Policy
	}

	m := map[string]any{
		workloadLabel:          v.Workload,
		fieldMetric:            v.Metric,
		schedulerLabel:         v.Scheduler,
		"blocks":               v.Blocks,
		"geometric_mean_ratio": r6(v.Ratio),
		"ci_low":               nil,
		"ci_high":              nil,
		"bootstrap_low":        nil,
		"bootstrap_high":       nil,
		"decision":             v.Decision,
		"effect":               v.Effect,
		"descriptive":          v.Descriptive,
		"contrast":             v.Contrast,
		"policy":               policy,
		"family":               v.Family,
	}
	lo, hi, bl, bh := nanText, nanText, nanText, nanText

	if v.Decision != "incomplete" {
		m["ci_low"] = r6(v.CILow)
		m["ci_high"] = r6(v.CIHigh)
		m["bootstrap_low"] = r6(v.BootstrapLow)
		m["bootstrap_high"] = r6(v.BootstrapHigh)
		lo = fmt.Sprintf("%.6f", v.CILow)
		hi = fmt.Sprintf("%.6f", v.CIHigh)
		bl = fmt.Sprintf("%.6f", v.BootstrapLow)
		bh = fmt.Sprintf("%.6f", v.BootstrapHigh)
	}

	desc := "no"
	if v.Descriptive {
		desc = "yes"
	}

	row := []string{
		"historical-unverified",
		v.Workload,
		v.Metric,
		v.Scheduler,
		strconv.Itoa(v.Blocks),
		fmt.Sprintf("%.6f", v.Ratio),
		lo,
		hi,
		bl,
		bh,
		v.Decision,
		fmt.Sprintf("%.2f", v.Effect),
		desc,
		v.Contrast,
		v.Policy,
		v.Family,
	}

	return m, row
}

func publishFactorial(output, blocks string, csvData, raw []byte, samplePath string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}

	if err := rejectFactorialSampleOutput(output, samplePath); err != nil {
		return err
	}

	if err := evidencefile.Publish(filepath.Join(output, "summary.csv"), csvData, blocks); err != nil {
		return err
	}

	return evidencefile.Publish(filepath.Join(output, "summary.json"), raw, blocks)
}

func rejectFactorialSampleOutput(output, samplePath string) error {
	if samplePath == "" {
		return nil
	}

	source, e := os.Stat(samplePath)
	if e != nil {
		return e
	}

	for _, name := range []string{"summary.csv", "summary.json"} {
		target, e := os.Lstat(filepath.Join(output, name))
		if e == nil && os.SameFile(source, target) {
			return fmt.Errorf("output is the sample-size input")
		}

		if e != nil && !os.IsNotExist(e) {
			return e
		}
	}

	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
