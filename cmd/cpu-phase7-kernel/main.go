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

type matrixIdentity struct {
	node, kernel string
	cpus         int
	elapsed      float64
}

func matrixGroupSpecValid(match *scenarios.ModeGroup, r *row) bool {
	return match != nil && match.Kind == r.Kind && match.Parent == r.Parent && match.Weight == r.Weight &&
		match.Threads == r.Threads
}

func findMatrixGroup(groups []scenarios.ModeGroup, name string) *scenarios.ModeGroup {
	for i := range groups {
		if groups[i].Name == name {
			return &groups[i]
		}
	}

	return nil
}

func validateMatrixGroupSpec(match *scenarios.ModeGroup, r *row) error {
	if !matrixGroupSpecValid(match, r) {
		return fmt.Errorf("invalid group specification %s/%s", r.Scenario, r.Group)
	}

	if match.CPUMax != "" && r.CPUMax != match.CPUMax {
		return errors.New("unexpected quota")
	}

	if match.CPUMax == "" && !strings.HasPrefix(r.CPUMax, "max ") {
		return errors.New("unexpected unlimited quota")
	}

	return nil
}

func validateMatrixScenario(r *row) ([]scenarios.ModeGroup, error) {
	groups, err := scenarios.ModeGroups(r.Scenario)
	if err != nil {
		return nil, err
	}

	if _, err := scenarios.ModeMultiplier(r.Mode, 1, 1); err != nil {
		return nil, err
	}

	return groups, nil
}

func validMatrixIdentity(r *row) bool {
	return r.Run != "" && r.Arm != "" && r.Node != "" && r.Kernel != "" && r.CPUs >= 1 &&
		!r.Synthetic && r.Rep >= 1
}

func validMatrixElapsed(r *row) bool {
	return r.Elapsed > 0 && !math.IsNaN(r.Elapsed) && !math.IsInf(r.Elapsed, 0)
}

func validateMatrixRowFields(r *row) error {
	if !validMatrixIdentity(r) || !validMatrixElapsed(r) || r.Usage == nil || r.Throttled == nil {
		return errors.New("missing identity or counters")
	}

	return nil
}

func addMatrixUsage(totals map[cell]uint64, c cell, usage uint64) error {
	if ^uint64(0)-totals[c] < usage {
		return errors.New("usage overflow")
	}

	totals[c] += usage

	return nil
}

func recordMatrixRow(
	r *row,
	c cell,
	seen map[string]bool,
	totals map[cell]uint64,
	complete map[cell]map[string]bool,
) error {
	sk := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", r.Run, r.Arm, r.Scenario, r.Mode, r.Rep, r.Group)
	if seen[sk] {
		return errors.New("duplicate matrix row")
	}

	seen[sk] = true

	if complete[c] == nil {
		complete[c] = map[string]bool{}
	}

	complete[c][r.Group] = true
	if r.Kind != "child" {
		if err := addMatrixUsage(totals, c, *r.Usage); err != nil {
			return err
		}
	}

	return nil
}

func validateMatrixLatency(r *row) error {
	for _, v := range []*float64{r.P50, r.P99, r.Max} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
			return errors.New("invalid latency")
		}
	}

	return nil
}

func validateMatrixRow(
	r *row,
	seen map[string]bool,
	identities map[string]matrixIdentity,
	totals map[cell]uint64,
	complete map[cell]map[string]bool,
) error {
	groups, err := validateMatrixScenario(r)
	if err != nil {
		return err
	}

	if err := validateMatrixRowFields(r); err != nil {
		return err
	}

	id := matrixIdentity{r.Node, r.Kernel, r.CPUs, r.Elapsed}
	if old, ok := identities[r.Arm]; ok && old != id {
		return errors.New("inconsistent arm identity or duration")
	}

	identities[r.Arm] = id
	if err := validateMatrixGroupSpec(findMatrixGroup(groups, r.Group), r); err != nil {
		return err
	}

	c := cell{r.Run, r.Arm, r.Scenario, r.Mode, r.Rep}
	if err := recordMatrixRow(r, c, seen, totals, complete); err != nil {
		return err
	}

	return validateMatrixLatency(r)
}

func collectMatrixTotals(rows []row) (map[cell]uint64, error) {
	totals := map[cell]uint64{}
	seen := map[string]bool{}
	complete := map[cell]map[string]bool{}
	identities := map[string]matrixIdentity{}

	for i := range rows {
		r := &rows[i]
		if err := validateMatrixRow(r, seen, identities, totals, complete); err != nil {
			return nil, err
		}
	}

	for c, got := range complete {
		groups, _ := scenarios.ModeGroups(c.scenario)
		if len(got) != len(groups) || totals[c] == 0 {
			return nil, errors.New("incomplete or empty measurement cell")
		}
	}

	return totals, nil
}

func aggregateMatrixRow(r *row, totals map[cell]uint64, buckets map[key]*bucket) error {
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
		return errors.New("inconsistent group configuration")
	}

	b.base.Reps++

	b.usage += float64(*r.Usage)
	if ^uint64(0)-b.base.ThrottledTotal < *r.Throttled {
		return errors.New("throttle overflow")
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

	return nil
}

func aggregateMatrixBuckets(rows []row, totals map[cell]uint64) (map[key]*bucket, error) {
	buckets := map[key]*bucket{}
	for i := range rows {
		if err := aggregateMatrixRow(&rows[i], totals, buckets); err != nil {
			return nil, err
		}
	}

	return buckets, nil
}

func shareStats(shares []float64) (mean, minValue, maxValue *float64) {
	sum, lo, hi := 0.0, 1.0, 0.0
	for _, v := range shares {
		sum += v
		lo = math.Min(lo, v)
		hi = math.Max(hi, v)
	}

	meanValue := rounded(sum/float64(len(shares)), 1e4)
	lo = rounded(lo, 1e4)
	hi = rounded(hi, 1e4)

	return &meanValue, &lo, &hi
}

func setMatrixLatencyMeans(base *summary, latency [3][]float64) {
	fields := []**float64{&base.P50, &base.P99, &base.Max}

	for i, vals := range latency {
		if len(vals) > 0 {
			sum := 0.0
			for _, v := range vals {
				sum += v
			}

			x := rounded(sum/float64(len(vals)), 10)
			*fields[i] = &x
		}
	}
}

func summarizeMatrixBucket(b *bucket) summary {
	b.base.CPUSecondsMean = rounded(b.usage/float64(b.base.Reps)/1e6, 1e4)
	if len(b.shares) > 0 {
		b.base.ShareMean, b.base.ShareMin, b.base.ShareMax = shareStats(b.shares)
	}

	setMatrixLatencyMeans(&b.base, b.latency)

	return b.base
}

func finalizeMatrixBuckets(buckets map[key]*bucket) []summary {
	out := make([]summary, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, summarizeMatrixBucket(b))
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

	return out
}

func reduce(rows []row) ([]summary, error) {
	if len(rows) == 0 || len(rows) > 100000 {
		return nil, errors.New("empty or excessive matrix")
	}

	totals, err := collectMatrixTotals(rows)
	if err != nil {
		return nil, err
	}

	buckets, err := aggregateMatrixBuckets(rows, totals)
	if err != nil {
		return nil, err
	}

	return finalizeMatrixBuckets(buckets), nil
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

func appendMatrixRows(rows []row, path string) ([]row, error) {
	raw, err := evidencefile.Read(path, 16<<20)
	if err != nil {
		return rows, err
	}

	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 4096), 1<<20)

	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}

		if err := evidencefile.ValidateJSON(line, 1<<20); err != nil {
			return rows, err
		}

		var r row
		if err := json.Unmarshal(line, &r); err != nil {
			return rows, err
		}

		rows = append(rows, r)
		if len(rows) > 100000 {
			return rows, errors.New("too many rows")
		}
	}

	if err := scan.Err(); err != nil {
		return rows, err
	}

	return rows, nil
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
		var err error

		rows, err = appendMatrixRows(rows, path)
		if err != nil {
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
