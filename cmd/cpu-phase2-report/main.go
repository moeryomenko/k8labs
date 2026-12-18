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

func report(dir string, out io.Writer) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("no Phase 2 evidence")
	}
	rows := make([]evidence, 0, len(paths))
	for _, path := range paths {
		if filepath.Base(path) == summaryJsonFile {
			continue
		}
		raw, e := evidencefile.ReadJSON(path, 8<<20)
		if e != nil {
			return e
		}
		var row evidence
		if e = json.Unmarshal(raw, &row); e != nil {
			return fmt.Errorf("%s: %w", path, e)
		}
		if row.Workload == "" || row.QoS == "" || row.ID == "" || !validQualification(row.Qualification) {
			return fmt.Errorf("%s: missing evidence identity", path)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return errors.New("no individual Phase 2 evidence")
	}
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
	var b strings.Builder
	fmt.Fprintln(&b, "CPU Limits Experiment Results (historical evidence)")
	fmt.Fprintln(&b, "UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established.")
	last := ""
	for _, r := range rows {
		if r.Workload != last {
			fmt.Fprintf(&b, "\n%s Workload\n", strings.ToUpper(r.Workload))
			last = r.Workload
		}
		fmt.Fprintf(&b, "\n  %s\n  Experiment: %s\n", strings.ToUpper(r.QoS), r.ID)
		if r.Qualification != "" {
			fmt.Fprintf(&b, "  Input qualification: %s\n", r.Qualification)
		}
		if r.Duration != nil {
			fmt.Fprintf(&b, "  Duration: %.1fs\n", *r.Duration)
		}
		if r.Exit != nil {
			fmt.Fprintf(&b, "  Exit code: %d\n", *r.Exit)
		}
		if m := stress.FindStringSubmatch(r.Logs); m != nil {
			vals := make([]float64, 6)
			for i := range vals {
				vals[i], err = strconv.ParseFloat(m[i+1], 64)
				if err != nil {
					return fmt.Errorf("invalid stress-ng statistic: %w", err)
				}
			}
			fmt.Fprintf(&b, "  Bogo ops: %.0f\n  Real time: %gs\n  User time: %gs\n  System time: %gs\n  Ops/s (real): %.2f\n  Ops/s (cpu): %.2f\n", vals[0], vals[1], vals[2], vals[3], vals[4], vals[5])
		}
		if (len(r.Baseline) == 0) != (len(r.Final) == 0) {
			return errors.New("one-sided node CPU counters")
		}
		if len(r.Baseline) > 0 && len(r.Final) > 0 {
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
			fmt.Fprintln(&b, "  Node CPU delta (ticks):")
			for _, k := range keys {
				fmt.Fprintf(&b, "    %s: %d\n", k, r.Final[k]-r.Baseline[k])
			}
		}
		if len(r.Cgroup) > 0 {
			fmt.Fprintln(&b, "  CFS stats:")
			for _, k := range []string{fieldNrPeriods, nrThrottledField, "throttled_time"} {
				if v, ok := r.Cgroup[k]; ok {
					fmt.Fprintf(&b, "    %s: %v\n", k, v)
				}
			}
		}
	}
	fmt.Fprintln(&b, "\nSummary: Bogo Ops/s (Real Time) by QoS Class")
	last = ""
	for _, r := range rows {
		if r.Workload != last {
			fmt.Fprintf(&b, "\n%s:\n", r.Workload)
			last = r.Workload
		}
		m := stress.FindStringSubmatch(r.Logs)
		if m == nil {
			fmt.Fprintf(&b, "  %s: unavailable\n", r.QoS)
		} else {
			fmt.Fprintf(&b, "  %s: %s ops/s\n", r.QoS, m[5])
		}
	}
	_, err = io.WriteString(out, b.String())
	return err
}
func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "quick" {
		return quickCommand(args[1:], out)
	}
	if len(args) > 0 && args[0] == "throttling" {
		return throttleCommand(args[1:], out)
	}
	if len(args) > 0 && args[0] == "dashboard" {
		return dashboardCommand(args[1:], out)
	}
	if len(args) > 0 && args[0] == "guide" {
		return guideCommand(args[1:], out)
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
