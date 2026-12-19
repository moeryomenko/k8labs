// Command cpu-phase2-report summarizes historical Phase 2 evidence offline.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type evidence struct {
	Qualification string           `json:"qualification"`
	Workload      string           `json:"workload_type"`
	QoS           string           `json:"qos_class"`
	ID            string           `json:"experiment_id"`
	Duration      *float64         `json:"duration_seconds"`
	Exit          *int             `json:"workload_exit_code"`
	Logs          string           `json:"workload_logs"`
	Baseline      map[string]int64 `json:"baseline_node_cpu"`
	Final         map[string]int64 `json:"final_node_cpu"`
	Cgroup        map[string]any   `json:"final_cgroup"`
}

var stress = regexp.MustCompile(`cpu\s+([0-9]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)`)

func validQualification(s string) bool { return s == "" || s == "UNQUALIFIED" }

func readReportEvidenceRow(path string) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var row evidence
	if err := json.Unmarshal(raw, &row); err != nil {
		return evidence{}, fmt.Errorf("%s: %w", path, err)
	}

	if row.Workload == "" || row.QoS == "" || row.ID == "" || !validQualification(row.Qualification) {
		return evidence{}, fmt.Errorf("%s: missing evidence identity", path)
	}

	return row, nil
}

func loadReportEvidenceRows(dir string) ([]evidence, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	if len(paths) == 0 {
		return nil, errors.New("no Phase 2 evidence")
	}

	rows := make([]evidence, 0, len(paths))
	for _, path := range paths {
		if filepath.Base(path) == summaryJsonFile {
			continue
		}

		row, err := readReportEvidenceRow(path)
		if err != nil {
			return nil, err
		}

		rows = append(rows, row)
	}

	if len(rows) == 0 {
		return nil, errors.New("no individual Phase 2 evidence")
	}

	return rows, nil
}

func sortReportRows(rows []evidence) {
	order := map[string]int{"besteffort": 0, "burstable": 1, "guaranteed": 2}

	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Workload != rows[j].Workload {
			return rows[i].Workload < rows[j].Workload
		}

		a, aok := order[rows[i].QoS]
		b, bok := order[rows[j].QoS]

		if !aok {
			a = 99
		}

		if !bok {
			b = 99
		}

		return a < b
	})
}

func writeReportStress(b *strings.Builder, logs string) error {
	m := stress.FindStringSubmatch(logs)
	if m == nil {
		return nil
	}

	vals := make([]float64, 6)
	for i := range vals {
		v, err := strconv.ParseFloat(m[i+1], 64)
		if err != nil {
			return fmt.Errorf("invalid stress-ng statistic: %w", err)
		}

		vals[i] = v
	}

	fmt.Fprintf(
		b,
		"  Bogo ops: %.0f\n  Real time: %gs\n  User time: %gs\n  System time: %gs\n  Ops/s (real): %.2f\n  Ops/s (cpu): %.2f\n",
		vals[0],
		vals[1],
		vals[2],
		vals[3],
		vals[4],
		vals[5],
	)

	return nil
}

func writeReportNodeCPU(b *strings.Builder, r evidence) error {
	if (len(r.Baseline) == 0) != (len(r.Final) == 0) {
		return errors.New("one-sided node CPU counters")
	}

	if len(r.Baseline) == 0 {
		return nil
	}

	if len(r.Baseline) != len(r.Final) {
		return errors.New("CPU counter sets differ")
	}

	keys := make([]string, 0, len(r.Final))
	for k, v := range r.Final {
		old, ok := r.Baseline[k]
		if !ok || old < 0 || v < old {
			return fmt.Errorf("missing or reset CPU counter %s", k)
		}

		keys = append(keys, k)
	}

	sort.Strings(keys)
	fmt.Fprintln(b, "  Node CPU delta (ticks):")

	for _, k := range keys {
		fmt.Fprintf(b, "    %s: %d\n", k, r.Final[k]-r.Baseline[k])
	}

	return nil
}

func writeReportCgroup(b *strings.Builder, group map[string]any) {
	if len(group) == 0 {
		return
	}

	fmt.Fprintln(b, "  CFS stats:")

	for _, k := range []string{fieldNrPeriods, nrThrottledField, "throttled_time"} {
		if v, ok := group[k]; ok {
			fmt.Fprintf(b, "    %s: %v\n", k, v)
		}
	}
}

func writeReportRow(b *strings.Builder, r evidence) error {
	fmt.Fprintf(b, "\n  %s\n  Experiment: %s\n", strings.ToUpper(r.QoS), r.ID)

	if r.Qualification != "" {
		fmt.Fprintf(b, "  Input qualification: %s\n", r.Qualification)
	}

	if r.Duration != nil {
		fmt.Fprintf(b, "  Duration: %.1fs\n", *r.Duration)
	}

	if r.Exit != nil {
		fmt.Fprintf(b, "  Exit code: %d\n", *r.Exit)
	}

	if err := writeReportStress(b, r.Logs); err != nil {
		return err
	}

	if err := writeReportNodeCPU(b, r); err != nil {
		return err
	}

	writeReportCgroup(b, r.Cgroup)

	return nil
}

func writeReportRows(b *strings.Builder, rows []evidence) error {
	last := ""
	for _, r := range rows {
		if r.Workload != last {
			fmt.Fprintf(b, "\n%s Workload\n", strings.ToUpper(r.Workload))
			last = r.Workload
		}

		if err := writeReportRow(b, r); err != nil {
			return err
		}
	}

	return nil
}

func writeReportSummary(b *strings.Builder, rows []evidence) {
	fmt.Fprintln(b, "\nSummary: Bogo Ops/s (Real Time) by QoS Class")

	last := ""
	for _, r := range rows {
		if r.Workload != last {
			fmt.Fprintf(b, "\n%s:\n", r.Workload)
			last = r.Workload
		}

		m := stress.FindStringSubmatch(r.Logs)
		if m == nil {
			fmt.Fprintf(b, "  %s: unavailable\n", r.QoS)
		} else {
			fmt.Fprintf(b, "  %s: %s ops/s\n", r.QoS, m[5])
		}
	}
}

func report(dir string, out io.Writer) error {
	rows, err := loadReportEvidenceRows(dir)
	if err != nil {
		return err
	}

	sortReportRows(rows)

	var b strings.Builder
	fmt.Fprintln(&b, "CPU Limits Experiment Results (historical evidence)")
	fmt.Fprintln(&b, "UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established.")

	if err := writeReportRows(&b, rows); err != nil {
		return err
	}

	writeReportSummary(&b, rows)
	_, err = io.WriteString(out, b.String())

	return err
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "quick":
			return quickCommand(args[1:], out)
		case "throttling":
			return throttleCommand(args[1:], out)
		case "dashboard":
			return dashboardCommand(args[1:], out)
		case "guide":
			return guideCommand(args[1:], out)
		}
	}

	f := flag.NewFlagSet("cpu-phase2-report", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")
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
		fmt.Fprintln(os.Stderr, "cpu-phase2-report:", err)
		os.Exit(1)
	}
}
