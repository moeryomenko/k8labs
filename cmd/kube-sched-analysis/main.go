// kube-sched-analysis reduces offline placement CSV to paired-block summaries.
package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	control = "least-allocated"
	latency = "submit_to_scheduled_p99_ms"
)

type pod struct {
	block, profile   string
	value            float64
	pending, correct bool
}
type metric struct {
	block, profile, name string
	value                float64
}
type comparison struct {
	Metric   string  `json:"metric"`
	Profile  string  `json:"profile"`
	Blocks   int     `json:"blocks"`
	Ratio    float64 `json:"geometric_mean_ratio"`
	Low      float64 `json:"ci_low"`
	High     float64 `json:"ci_high"`
	Decision string  `json:"decision"`
}
type skip struct {
	Metric  string `json:"metric"`
	Profile string `json:"profile,omitempty"`
	Reason  string `json:"reason"`
	Shared  *int   `json:"shared_blocks,omitempty"`
}
type summary struct {
	Version     int          `json:"schema_version"`
	Control     string       `json:"control_profile"`
	Effect      float64      `json:"practical_effect"`
	Minimum     int          `json:"min_blocks_for_verdict"`
	Lower       []string     `json:"lower_is_better_metrics"`
	Comparisons []comparison `json:"comparisons"`
	Skipped     []skip       `json:"skipped"`
}

func readPods(r io.Reader) ([]pod, error) {
	c := csv.NewReader(r)

	header, e := c.Read()
	if e != nil {
		return nil, e
	}

	indices := map[string]int{}
	for i, k := range header {
		indices[k] = i
	}

	return readPodRows(c, indices)
}

func readPodRows(c *csv.Reader, indices map[string]int) ([]pod, error) {
	for _, k := range []string{"block_id", "profile", "pod", "latency_ms", "unschedulable", "correct"} {
		if _, ok := indices[k]; !ok {
			return nil, fmt.Errorf("missing required column: %s", k)
		}
	}

	truth := func(s string) bool {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "true", "yes":
			return true
		}

		return false
	}

	var rows []pod

	for {
		a, e := c.Read()
		if errors.Is(e, io.EOF) {
			break
		}

		if e != nil {
			return nil, e
		}

		v, e := strconv.ParseFloat(a[indices["latency_ms"]], 64)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("invalid latency")
		}

		rows = append(
			rows,
			pod{
				strings.TrimSpace(a[indices["block_id"]]),
				strings.TrimSpace(a[indices["profile"]]),
				v,
				truth(a[indices["unschedulable"]]),
				truth(a[indices["correct"]]),
			},
		)
	}

	return rows, nil
}

func percentile(v []float64, p float64) (float64, error) {
	if len(v) == 0 {
		return 0, errors.New("empty percentile")
	}

	v = append([]float64(nil), v...)
	sort.Float64s(v)
	rank := p / 100 * float64(len(v)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	f := rank - float64(lo)

	return v[lo]*(1-f) + v[hi]*f, nil
}

func blockMetrics(rows []pod) []metric {
	type key struct{ b, p string }

	groups := map[key][]pod{}

	for _, r := range rows {
		k := key{r.block, r.profile}
		groups[k] = append(groups[k], r)
	}

	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].b == keys[j].b {
			return keys[i].p < keys[j].p
		}

		return keys[i].b < keys[j].b
	})

	var result []metric

	for _, k := range keys {
		var vals []float64

		correct := 0

		for _, r := range groups[k] {
			if !r.pending {
				vals = append(vals, r.value)
			}

			if r.correct {
				correct++
			}
		}

		if len(vals) > 0 {
			v, _ := percentile(vals, 99)
			result = append(result, metric{k.b, k.p, latency, v})
		}

		result = append(result, metric{k.b, k.p, "correct_placement_rate", float64(correct) / float64(len(groups[k]))})
	}

	return result
}

func decision(lo, hi, point float64) string {
	band := math.Log(1.05)
	if lo > 0 && point >= band {
		return "improvement"
	}

	if hi < 0 && point <= -band {
		return "regression"
	}

	if lo >= -band && hi <= band {
		return "equivalent"
	}

	return "inconclusive"
}
func rounded(v float64) float64 { return math.RoundToEven(v*1e6) / 1e6 }
func compare(ms []metric) (summary, error) {
	r := summary{1, control, .05, 3, []string{latency}, []comparison{}, []skip{}}

	m, err := collectMetrics(ms)
	if err != nil {
		return r, err
	}

	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}

	sort.Strings(names)

	for _, name := range names {
		if err := compareMetric(&r, name, m[name]); err != nil {
			return r, err
		}
	}

	return r, nil
}

func collectMetrics(ms []metric) (map[string]map[string]map[string]float64, error) {
	m := map[string]map[string]map[string]float64{}
	for _, x := range ms {
		if m[x.name] == nil {
			m[x.name] = map[string]map[string]float64{}
		}

		if m[x.name][x.profile] == nil {
			m[x.name][x.profile] = map[string]float64{}
		}

		p := m[x.name][x.profile]
		if _, ok := p[x.block]; ok {
			return nil, errors.New("duplicate placement metric")
		}

		p[x.block] = x.value
	}

	return m, nil
}

func compareMetric(r *summary, name string, profiles map[string]map[string]float64) error {
	c := profiles[control]
	if len(c) == 0 {
		r.Skipped = append(r.Skipped, skip{Metric: name, Reason: "no control profile"})
		return nil
	}

	arms := make([]string, 0, len(profiles))
	for p := range profiles {
		if p != control {
			arms = append(arms, p)
		}
	}

	sort.Strings(arms)

	for _, arm := range arms {
		if err := compareArm(r, name, arm, profiles, c); err != nil {
			return err
		}
	}

	return nil
}

func compareArm(r *summary, name, arm string, profiles map[string]map[string]float64, c map[string]float64) error {
	shared := sharedBlocks(c, profiles[arm])

	n := len(shared)
	if n < 3 {
		r.Skipped = append(r.Skipped, skip{Metric: name, Profile: arm, Reason: "fewer than 3 paired blocks", Shared: &n})
		return nil
	}

	logs, err := logRatios(shared, profiles[arm], c, name == latency)
	if err != nil {
		return err
	}

	mean, half := logStats(logs)
	r.Comparisons = append(
		r.Comparisons,
		comparison{
			name,
			arm,
			n,
			rounded(math.Exp(mean)),
			rounded(math.Exp(mean - half)),
			rounded(math.Exp(mean + half)),
			decision(mean-half, mean+half, mean),
		},
	)

	return nil
}

func sharedBlocks(c, arm map[string]float64) []string {
	shared := make([]string, 0, len(c))
	for b := range c {
		if _, ok := arm[b]; ok {
			shared = append(shared, b)
		}
	}

	sort.Strings(shared)

	return shared
}

func logRatios(shared []string, arm, c map[string]float64, lower bool) ([]float64, error) {
	logs := make([]float64, 0, len(shared))
	for _, b := range shared {
		a, base := arm[b], c[b]
		if a <= 0 || base <= 0 {
			return nil, errors.New("metric values must be strictly positive")
		}

		v := math.Log(a / base)
		if lower {
			v = -v
		}

		logs = append(logs, v)
	}

	return logs, nil
}

func logStats(logs []float64) (mean, half float64) {
	for _, v := range logs {
		mean += v
	}

	mean /= float64(len(logs))

	variance := 0.0
	for _, v := range logs {
		variance += (v - mean) * (v - mean)
	}

	z := math.Sqrt2 * math.Erfinv(.95)
	z2 := z * z
	z3 := z2 * z
	z5 := z3 * z2
	z7 := z5 * z2
	d := float64(len(logs) - 1)
	t := z + (z3+z)/(4*d) + (5*z5+16*z3+3*z)/(96*d*d) + (3*z7+19*z5+17*z3-15*z)/(384*d*d*d)

	return mean, t * math.Sqrt(variance/d/float64(len(logs)))
}

func run(input, dir string) error {
	f, e := os.Open(input)
	if e != nil {
		return e
	}
	defer func() { _ = f.Close() }()

	rows, e := readPods(f)
	if e != nil {
		return e
	}

	r, e := compare(blockMetrics(rows))
	if e != nil {
		return e
	}

	if e := os.MkdirAll(dir, 0o755); e != nil {
		return e
	}

	if e := writeComparisonCSV(filepath.Join(dir, "summary.csv"), r.Comparisons); e != nil {
		return e
	}

	return writeAnalysisSummary(dir, r)
}

func writeComparisonCSV(path string, comparisons []comparison) error {
	out, e := os.Create(path)
	if e != nil {
		return e
	}

	w := csv.NewWriter(out)

	e = w.Write([]string{"metric", "profile", "blocks", "geometric_mean_ratio", "ci_low", "ci_high", "decision"})
	for _, v := range comparisons {
		if e == nil {
			e = w.Write(
				[]string{
					v.Metric,
					v.Profile,
					strconv.Itoa(v.Blocks),
					fmt.Sprintf("%.6f", v.Ratio),
					fmt.Sprintf("%.6f", v.Low),
					fmt.Sprintf("%.6f", v.High),
					v.Decision,
				},
			)
		}
	}

	w.Flush()

	if e == nil {
		e = w.Error()
	}

	if ce := out.Close(); e == nil {
		e = ce
	}

	return e
}

func writeAnalysisSummary(dir string, r summary) error {
	raw, e := json.MarshalIndent(r, "", "  ")
	if e != nil {
		return e
	}

	if e := os.WriteFile(filepath.Join(dir, summaryJsonFile), append(raw, 10), 0o600); e != nil {
		return e
	}

	for _, skipped := range r.Skipped {
		if skipped.Profile == "" {
			fmt.Fprintf(os.Stderr, "skipped: {'metric': '%s', 'reason': '%s'}\n", skipped.Metric, skipped.Reason)
		} else {
			fmt.Fprintf(os.Stderr, "skipped: {'metric': '%s', 'profile': '%s', 'reason': '%s', 'shared_blocks': %d}\n", skipped.Metric, skipped.Profile, skipped.Reason, *skipped.Shared)
		}
	}

	if len(r.Comparisons) == 0 {
		return errors.New("ERROR: no comparable paired blocks produced a comparison")
	}

	fmt.Printf("wrote %d comparisons to %s\n", len(r.Comparisons), dir)

	return nil
}

func main() {
	p := flag.String("pods", "", "pod CSV")
	d := flag.String("output-dir", "", "output directory")

	flag.Parse()

	if *p == "" || *d == "" {
		fmt.Fprintln(os.Stderr, "--pods and --output-dir are required")
		os.Exit(2)
	}

	if e := run(*p, *d); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
