// Command cpu-phase3-traces summarizes unqualified historical text traces.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type event struct {
	Timestamp uint64 `json:"timestamp_ms"`
	Command   string `json:"comm"`
	PID       uint64 `json:"pid"`
	Duration  uint64 `json:"throttled_us"`
}
type summary struct {
	Workload string   `json:"workload"`
	Observed int      `json:"observed_event_rows"`
	Claimed  *uint64  `json:"claimed_event_count"`
	Total    uint64   `json:"observed_throttled_us"`
	Min      *uint64  `json:"minimum_us"`
	Max      *uint64  `json:"maximum_us"`
	Mean     *float64 `json:"mean_us"`
	Events   []event  `json:"events"`
	Note     string   `json:"qualification"`
}

var (
	safe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	eventLine = regexp.MustCompile(`^(\d+)\s+(\S+)\s+(\d+)\s+(\d+)(?:\s|$)`)
	claimLine = regexp.MustCompile(`^Total throttle events:\s*(\d+)\s*$`)
)

func parse(workload string, raw []byte) (summary, error) {
	s := summary{
		Workload: workload,
		Events:   []event{},
		Note:     "Historical text only: probe identity, coverage, loss, run identity and cgroup continuity are unverified. Event rows and reported summary counts may differ; no causal or correlation claim is made.",
	}
	if !safe.MatchString(workload) {
		return s, errors.New("invalid workload name")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if m := claimLine.FindStringSubmatch(line); m != nil {
			if s.Claimed != nil {
				return s, errors.New("duplicate event summary")
			}
			n, e := strconv.ParseUint(m[1], 10, 64)
			if e != nil {
				return s, e
			}
			s.Claimed = &n
			continue
		}
		m := eventLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ts, e := strconv.ParseUint(m[1], 10, 64)
		if e != nil {
			return s, e
		}
		pid, e := strconv.ParseUint(m[3], 10, 64)
		if e != nil {
			return s, e
		}
		duration, e := strconv.ParseUint(m[4], 10, 64)
		if e != nil {
			return s, e
		}
		if math.MaxUint64-s.Total < duration {
			return s, errors.New("duration overflow")
		}
		s.Total += duration
		s.Events = append(s.Events, event{ts, m[2], pid, duration})
		if len(s.Events) > 1000000 {
			return s, errors.New("too many event rows")
		}
		if s.Min == nil || duration < *s.Min {
			v := duration
			s.Min = &v
		}
		if s.Max == nil || duration > *s.Max {
			v := duration
			s.Max = &v
		}
	}
	s.Observed = len(s.Events)
	if s.Observed > 0 {
		v := float64(s.Total) / float64(s.Observed)
		s.Mean = &v
	}
	return s, nil
}

func generate(dir, workload string, compare bool) (map[string][]byte, error) {
	if workload != "" && !safe.MatchString(workload) {
		return nil, errors.New("invalid workload")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "bpf-trace-*.txt"))
	if err != nil {
		return nil, err
	}
	if len(paths) > 200 {
		return nil, errors.New("too many traces")
	}
	var rows []summary
	seen := map[string]bool{}
	for _, p := range paths {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "bpf-trace-"), ".txt")
		if !safe.MatchString(name) {
			return nil, errors.New("invalid trace filename")
		}
		if workload != "" && name != workload {
			continue
		}
		if seen[name] {
			return nil, errors.New("duplicate workload trace")
		}
		seen[name] = true
		raw, e := evidencefile.Read(p, 16<<20)
		if e != nil {
			return nil, e
		}
		v, e := parse(name, raw)
		if e != nil {
			return nil, e
		}
		rows = append(rows, v)
	}
	if len(rows) == 0 {
		return nil, errors.New("no matching traces")
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Workload < rows[j].Workload })
	files := map[string][]byte{}
	var report strings.Builder
	report.WriteString(
		"# Historical BPF trace summary\n\nProbe identity, coverage, event loss, run identity and cgroup continuity are unverified. These rows do not establish correlation or causality. Reported counts may differ from observed event rows.\n\n| workload | observed event rows | claimed event count | observed total (us) | mean (us) |\n|---|---:|---:|---:|---:|\n",
	)
	for _, r := range rows {
		raw, e := json.MarshalIndent(r, "", "  ")
		if e != nil {
			return nil, e
		}
		files[r.Workload+"-analysis.json"] = append(raw, '\n')
		claimed, mean := "unavailable", "unavailable"
		if r.Claimed != nil {
			claimed = strconv.FormatUint(*r.Claimed, 10)
		}
		if r.Mean != nil {
			mean = fmt.Sprintf("%.3f", *r.Mean)
		}
		fmt.Fprintf(&report, "| %s | %d | %s | %d | %s |\n", r.Workload, r.Observed, claimed, r.Total, mean)
	}
	if compare {
		files["comparison-report.md"] = []byte(report.String())
	}
	return files, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase3-traces", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("trace-dir", "research/cpu-limits/phase3/bpf-traces", "")
	workload := f.String("workload", "", "")
	compare := f.Bool("compare", false, "")
	dest := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *dest == "" {
		return errors.New("fresh output directory required")
	}
	files, err := generate(*dir, *workload, *compare)
	if err != nil {
		return err
	}
	if err := evidencefile.PublishDir(*dest, files); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "wrote %d artifacts\n", len(files))
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase3-traces --output-dir NEW_DIR [--trace-dir DIR] [--workload NAME] [--compare]")
			return
		}
		fmt.Fprintln(os.Stderr, "cpu-phase3-traces:", err)
		os.Exit(1)
	}
}
