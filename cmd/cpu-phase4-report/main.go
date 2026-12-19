// Command cpu-phase4-report summarizes historical paired cgroup observations.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type evidence struct {
	ID     string `json:"experiment_id"`
	Config struct {
		Name    string `json:"name"`
		Limit   string `json:"limit"`
		Request string `json:"request"`
	} `json:"test_config"`
	Exit        *int              `json:"workload_exit_code"`
	Duration    *float64          `json:"duration_seconds"`
	Before      map[string]uint64 `json:"baseline_cgroup"`
	After       map[string]uint64 `json:"final_cgroup"`
	Performance *struct {
		Rate *float64 `json:"bogo_ops_per_sec_real"`
	} `json:"performance"`
}

func md(s string) string {
	s = html.EscapeString(s)

	return strings.NewReplacer("\\", "\\\\", "|", "\\|", "[", "\\[", "]", "\\]", "(", "\\(", ")", "\\)", "!", "\\!", "`", "\\`", "\n", " ", "\r", " ").
		Replace(s)
}

func readPhase4Row(path string, seen map[string]bool) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var r evidence
	if err := json.Unmarshal(raw, &r); err != nil {
		return evidence{}, fmt.Errorf("%s: %w", path, err)
	}

	if err := validateRun(seen, &r); err != nil {
		return evidence{}, err
	}

	seen[r.ID] = true

	return r, nil
}

func loadPhase4Rows(dir string) ([]evidence, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	var rows []evidence

	seen := map[string]bool{}

	for _, p := range paths {
		if filepath.Base(p) == "throttling-summary.json" {
			continue
		}

		r, err := readPhase4Row(p, seen)
		if err != nil {
			return nil, err
		}

		rows = append(rows, r)
	}

	if len(rows) == 0 {
		return nil, errors.New("no Phase 4 evidence")
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	return rows, nil
}

func report(dir string, out io.Writer) error {
	rows, err := loadPhase4Rows(dir)
	if err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString(
		"# Phase 4 CPU throttling: historical evidence\n\nThese observations describe the recorded runs. A throttled period does not by itself quantify lost CPU time or prove a causal throughput change. Missing snapshots and performance values are unavailable.\n\n| run | configuration | CPU request | CPU limit | exit | duration (s) | bogo ops/s | throttled periods | throttled time (s) | CPU use (s) |\n|---|---|---|---|---:|---:|---:|---:|---:|---:|\n",
	)

	for _, r := range rows {
		if err := writeRunRow(&b, r); err != nil {
			return err
		}
	}

	b.WriteString(
		"\n## Interpretation and limitations\n\nCompare matched runs with the same workload, measurement window and environment. Check exit status before interpreting performance. `cpu.stat` counters are cumulative, so only paired before/after deltas are reported. A zero-period interval cannot establish whether a quota existed. Counter resets and incomplete pairs invalidate a delta; the report does not substitute zero. The configured limit is reported as an input, not a verified runtime readback.\n",
	)

	n, e := io.WriteString(out, b.String())
	if e == nil && n != b.Len() {
		return io.ErrShortWrite
	}

	return e
}

func validateRun(seen map[string]bool, r *evidence) error {
	if r.ID == "" || r.Config.Name == "" || r.Config.Limit == "" || r.Config.Request == "" {
		return errors.New("missing experiment identity or configuration")
	}

	if seen[r.ID] {
		return errors.New("duplicate experiment identity")
	}

	return nil
}

func writeRunRow(b *strings.Builder, r evidence) error {
	exit, duration, rate, periods, throttled, usage := statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable
	if r.Exit != nil {
		exit = fmt.Sprint(*r.Exit)
	}

	if r.Duration != nil {
		if *r.Duration <= 0 {
			return errors.New("invalid duration")
		}

		duration = fmt.Sprintf("%.1f", *r.Duration)
	}

	if r.Performance != nil && r.Performance.Rate != nil {
		if *r.Performance.Rate < 0 {
			return errors.New("invalid throughput")
		}

		rate = fmt.Sprintf("%.2f", *r.Performance.Rate)
	}

	if (len(r.Before) == 0) != (len(r.After) == 0) {
		return errors.New("one-sided cgroup snapshots")
	}

	if len(r.Before) > 0 {
		d := map[string]uint64{}
		if err := collectCounterDeltas(r, d); err != nil {
			return err
		}

		periods = fmt.Sprintf("%d/%d", d["nr_throttled"], d["nr_periods"])
		throttled = fmt.Sprintf("%.3f", float64(d["throttled_usec"])/1e6)
		usage = fmt.Sprintf("%.3f", float64(d["usage_usec"])/1e6)
	}

	fmt.Fprintf(
		b,
		"| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
		md(r.ID),
		md(r.Config.Name),
		md(r.Config.Request),
		md(r.Config.Limit),
		exit,
		duration,
		rate,
		periods,
		throttled,
		usage,
	)

	return nil
}

func collectCounterDeltas(r evidence, d map[string]uint64) error {
	for _, key := range []string{"nr_periods", "nr_throttled", "throttled_usec", "usage_usec"} {
		a, aok := r.Before[key]

		z, zok := r.After[key]
		if !aok || !zok || z < a {
			return fmt.Errorf("%s: missing or reset %s", r.ID, key)
		}

		d[key] = z - a
	}

	if d["nr_throttled"] > d["nr_periods"] {
		return errors.New("throttled periods exceed total")
	}

	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase4-report", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("evidence-dir", "research/cpu-limits/phase4/evidence", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	return report(*dir, out)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase4-report:", err)
		os.Exit(1)
	}
}
