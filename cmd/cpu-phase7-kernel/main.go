// cpu-phase7-kernel summarizes historical scheduler matrix observations.
// Live scheduler mutation is deliberately unavailable.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
)

type row struct {
	Run       string   `json:"run_id"`
	Arm       string   `json:"arm_taken"`
	Scenario  string   `json:"scenario"`
	Mode      string   `json:"mode"`
	Group     string   `json:"group"`
	Kind      string   `json:"kind"`
	Parent    string   `json:"parent"`
	Node      string   `json:"node"`
	Kernel    string   `json:"kernel"`
	CPUs      int      `json:"cpus"`
	Elapsed   float64  `json:"elapsed_s"`
	Synthetic bool     `json:"synthetic"`
	CPUMax    string   `json:"cpu_max"`
	Rep       int      `json:"rep"`
	Weight    int      `json:"weight"`
	Threads   int      `json:"threads"`
	Usage     *uint64  `json:"usage_usec"`
	Throttled *uint64  `json:"nr_throttled"`
	P50       *float64 `json:"p50_us"`
	P99       *float64 `json:"p99_us"`
	Max       *float64 `json:"max_us"`
}
type summary struct {
	Arm            string   `json:"arm"`
	Scenario       string   `json:"scenario"`
	Mode           string   `json:"mode"`
	Group          string   `json:"group"`
	Kind           string   `json:"kind"`
	Weight         int      `json:"weight"`
	Threads        int      `json:"threads"`
	CPUMax         string   `json:"cpu_max"`
	Reps           int      `json:"reps"`
	ShareMean      *float64 `json:"share_mean"`
	ShareMin       *float64 `json:"share_min"`
	ShareMax       *float64 `json:"share_max"`
	CPUSecondsMean float64  `json:"cpu_seconds_mean"`
	ThrottledTotal uint64   `json:"throttled_total"`
	P50            *float64 `json:"p50_us_mean,omitempty"`
	P99            *float64 `json:"p99_us_mean,omitempty"`
	Max            *float64 `json:"max_us_mean,omitempty"`
}
type cell struct {
	run, arm, scenario, mode string
	rep                      int
}
type (
	key    struct{ arm, scenario, mode, group string }
	bucket struct {
		base    summary
		usage   float64
		shares  []float64
		latency [3][]float64
	}
)

func rounded(v, n float64) float64 { return math.Round(v*n) / n }
func reduce(rows []row) ([]summary, error) {
	if len(rows) == 0 || len(rows) > 100000 {
		return nil, errors.New("empty or excessive matrix")
	}
	totals := map[cell]uint64{}
	seen := map[string]bool{}
	complete := map[cell]map[string]bool{}
	type identity struct {
		node, kernel string
		cpus         int
		elapsed      float64
	}
	identities := map[string]identity{}
	for i := range rows {
		r := &rows[i]
		groups, e := scenarios.ModeGroups(r.Scenario)
		if e != nil {
			return nil, e
		}
		if _, e = scenarios.ModeMultiplier(r.Mode, 1, 1); e != nil {
			return nil, e
		}
		if r.Run == "" || r.Arm == "" || r.Node == "" || r.Kernel == "" || r.CPUs < 1 || r.Elapsed <= 0 ||
			math.IsNaN(r.Elapsed) ||
			math.IsInf(r.Elapsed, 0) ||
			r.Synthetic ||
			r.Rep < 1 ||
			r.Usage == nil ||
			r.Throttled == nil {
			return nil, errors.New("missing identity or counters")
		}
		id := identity{r.Node, r.Kernel, r.CPUs, r.Elapsed}
		if old, ok := identities[r.Arm]; ok && old != id {
			return nil, errors.New("inconsistent arm identity or duration")
		}
		identities[r.Arm] = id
		var match *scenarios.ModeGroup
		for i := range groups {
			if groups[i].Name == r.Group {
				match = &groups[i]
				break
			}
		}
		if match == nil || match.Kind != r.Kind || match.Parent != r.Parent || match.Weight != r.Weight ||
			match.Threads != r.Threads {
			return nil, fmt.Errorf("invalid group specification %s/%s", r.Scenario, r.Group)
		}
		if match.CPUMax != "" && r.CPUMax != match.CPUMax {
			return nil, errors.New("unexpected quota")
		}
		if match.CPUMax == "" && !strings.HasPrefix(r.CPUMax, "max ") {
			return nil, errors.New("unexpected unlimited quota")
		}
		c := cell{r.Run, r.Arm, r.Scenario, r.Mode, r.Rep}
		sk := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", r.Run, r.Arm, r.Scenario, r.Mode, r.Rep, r.Group)
		if seen[sk] {
			return nil, errors.New("duplicate matrix row")
		}
		seen[sk] = true
		if complete[c] == nil {
			complete[c] = map[string]bool{}
		}
		complete[c][r.Group] = true
		if r.Kind != "child" {
			if ^uint64(0)-totals[c] < *r.Usage {
				return nil, errors.New("usage overflow")
			}
			totals[c] += *r.Usage
		}
		for _, v := range []*float64{r.P50, r.P99, r.Max} {
			if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
				return nil, errors.New("invalid latency")
			}
		}
	}
	for c, got := range complete {
		groups, _ := scenarios.ModeGroups(c.scenario)
		if len(got) != len(groups) || totals[c] == 0 {
			return nil, errors.New("incomplete or empty measurement cell")
		}
	}
	buckets := map[key]*bucket{}
	for i := range rows {
		r := &rows[i]
		k := key{r.Arm, r.Scenario, r.Mode, r.Group}
		b := buckets[k]
		if b == nil {
			b = &bucket{
				base: summary{
					Arm:      r.Arm,
					Scenario: r.Scenario,
					Mode:     r.Mode,
					Group:    r.Group,
					Kind:     r.Kind,
					Weight:   r.Weight,
					Threads:  r.Threads,
					CPUMax:   r.CPUMax,
				},
			}
			buckets[k] = b
		}
		if b.base.CPUMax != r.CPUMax {
			return nil, errors.New("inconsistent group configuration")
		}
		b.base.Reps++
		b.usage += float64(*r.Usage)
		if ^uint64(0)-b.base.ThrottledTotal < *r.Throttled {
			return nil, errors.New("throttle overflow")
		}
		b.base.ThrottledTotal += *r.Throttled
		if r.Kind != "child" {
			c := cell{r.Run, r.Arm, r.Scenario, r.Mode, r.Rep}
			b.shares = append(b.shares, float64(*r.Usage)/float64(totals[c]))
		}
		for i, v := range []*float64{r.P50, r.P99, r.Max} {
			if v != nil {
				b.latency[i] = append(b.latency[i], *v)
			}
		}
	}
	out := make([]summary, 0, len(buckets))
	for _, b := range buckets {
		b.base.CPUSecondsMean = rounded(b.usage/float64(b.base.Reps)/1e6, 1e4)
		if len(b.shares) > 0 {
			sum, minv, maxv := 0.0, 1.0, 0.0
			for _, v := range b.shares {
				sum += v
				minv = math.Min(minv, v)
				maxv = math.Max(maxv, v)
			}
			mean := rounded(sum/float64(len(b.shares)), 1e4)
			minv = rounded(minv, 1e4)
			maxv = rounded(maxv, 1e4)
			b.base.ShareMean = &mean
			b.base.ShareMin = &minv
			b.base.ShareMax = &maxv
		}
		fields := []**float64{&b.base.P50, &b.base.P99, &b.base.Max}
		for i, vals := range b.latency {
			if len(vals) > 0 {
				sum := 0.0
				for _, v := range vals {
					sum += v
				}
				x := rounded(sum/float64(len(vals)), 10)
				*fields[i] = &x
			}
		}
		out = append(out, b.base)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return strings.Join(
			[]string{a.Scenario, a.Mode, a.Arm, a.Kind, a.Group},
			"\x00",
		) < strings.Join(
			[]string{b.Scenario, b.Mode, b.Arm, b.Kind, b.Group},
			"\x00",
		)
	})
	return out, nil
}

type inputs []string

func (i *inputs) String() string { return strings.Join(*i, ",") }
func (i *inputs) Set(v string) error {
	if v == "" || len(*i) >= 64 {
		return errors.New("invalid input list")
	}
	*i = append(*i, v)
	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase7-kernel", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var paths inputs
	f.Var(&paths, "input", "historical JSONL matrix (repeatable)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if len(paths) == 0 || f.NArg() != 0 {
		return errors.New("provide --input; live scheduler dispatch is unqualified")
	}
	var rows []row
	for _, path := range paths {
		raw, err := evidencefile.Read(path, 16<<20)
		if err != nil {
			return err
		}
		scan := bufio.NewScanner(bytes.NewReader(raw))
		scan.Buffer(make([]byte, 4096), 1<<20)
		for scan.Scan() {
			line := bytes.TrimSpace(scan.Bytes())
			if len(line) == 0 {
				continue
			}
			if err := evidencefile.ValidateJSON(line, 1<<20); err != nil {
				return err
			}
			var r row
			if err := json.Unmarshal(line, &r); err != nil {
				return err
			}
			rows = append(rows, r)
			if len(rows) > 100000 {
				return errors.New("too many rows")
			}
		}
		if err := scan.Err(); err != nil {
			return err
		}
	}
	result, err := reduce(rows)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).
		Encode(map[string]any{"scope": "offline historical observations", "provenance_verified": false, "campaign_verdict": false, "summary": result})
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase7-kernel --input MATRIX.jsonl [--input MATRIX.jsonl ...]")
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
