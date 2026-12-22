// Command cpu-phase3-charts renders historical Phase 2 observations as SVG.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type cgroup struct {
	CPUStat string `json:"cpu_stat"`
}
type evidence struct {
	ID       string  `json:"experiment_id"`
	Workload string  `json:"workload_type"`
	QoS      string  `json:"qos_class"`
	Exit     *int    `json:"workload_exit_code"`
	Logs     string  `json:"workload_logs"`
	Before   *cgroup `json:"baseline_cgroup"`
	After    *cgroup `json:"final_cgroup"`
}
type point struct {
	label   string
	value   float64
	extra   float64
	missing bool
}

var (
	safeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	stress   = regexp.MustCompile(`cpu\s+([0-9]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)`)
)

func stat(raw string) (map[string]uint64, error) {
	m := map[string]uint64{}

	for line := range strings.SplitSeq(raw, "\n") {
		v := strings.Fields(line)
		if len(v) == 0 {
			continue
		}

		if len(v) != 2 {
			return nil, errors.New("malformed cpu.stat")
		}

		if _, ok := m[v[0]]; ok {
			return nil, errors.New("duplicate cpu.stat counter")
		}

		n, e := strconv.ParseUint(v[1], 10, 64)
		if e != nil {
			return nil, e
		}

		m[v[0]] = n
	}

	return m, nil
}

func svg(title, unit string, points []point, stacked bool) []byte {
	var b strings.Builder

	height := 135 + len(points)*58

	subtitle := "Unit: " + unit
	if stacked {
		subtitle += "; blue: user CPU, orange: system CPU"
	}

	fmt.Fprintf(
		&b,
		`<svg xmlns="http://www.w3.org/2000/svg" width="1000" height="%d" viewBox="0 0 1000 %d" role="img"><title>%s</title><rect width="1000" height="%d" fill="white"/><text x="30" y="35" font-size="20">%s</text><text x="30" y="60" font-size="12">%s</text>`,
		height,
		height,
		html.EscapeString(title),
		height,
		html.EscapeString(title),
		html.EscapeString(subtitle),
	)

	if len(points) == 0 {
		b.WriteString(`<text x="30" y="100">NOT MEASURED: no complete observations</text></svg>`)
		return []byte(b.String())
	}

	maxValue := 0.0

	for _, p := range points {
		if !p.missing {
			maxValue = math.Max(maxValue, p.value+p.extra)
		}
	}

	if maxValue == 0 {
		maxValue = 1
	}

	for i, p := range points {
		y := 110 + i*58
		label := []rune(p.label)

		short := p.label
		if len(label) > 34 {
			short = string(label[:14]) + "..." + string(label[len(label)-14:])
		}

		fmt.Fprintf(
			&b,
			`<text x="30" y="%d" font-size="12"><title>%s</title>%s</text>`,
			y+16,
			html.EscapeString(p.label),
			html.EscapeString(short),
		)

		if p.missing {
			fmt.Fprintf(&b, `<text x="360" y="%d" font-size="12">NOT MEASURED</text>`, y+16)
			continue
		}

		w1, w2 := 500*p.value/maxValue, 500*p.extra/maxValue
		fmt.Fprintf(
			&b,
			`<rect x="360" y="%d" width="%.2f" height="20" fill="#287da1"><title>%s: %.3f %s</title></rect>`,
			y,
			w1,
			html.EscapeString(p.label),
			p.value,
			html.EscapeString(unit),
		)

		if p.extra > 0 {
			fmt.Fprintf(
				&b,
				`<rect x="%.2f" y="%d" width="%.2f" height="20" fill="#ef8a32"><title>%s system: %.3f seconds</title></rect>`,
				360+w1,
				y,
				w2,
				html.EscapeString(p.label),
				p.extra,
			)
		}

		fmt.Fprintf(&b, `<text x="870" y="%d" font-size="12">%.4g %s</text>`, y+16, p.value+p.extra, html.EscapeString(unit))
	}

	b.WriteString(`</svg>`)

	return []byte(b.String())
}

type chartGroup struct{ throughput, cpu, throttle []point }

func readChartEvidence(path string) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var r evidence
	if err := json.Unmarshal(raw, &r); err != nil {
		return evidence{}, err
	}

	if r.ID == "" || !safeName.MatchString(r.Workload) || r.QoS == "" {
		return evidence{}, errors.New("invalid evidence identity")
	}

	if strings.IndexFunc(r.ID+r.QoS, unicode.IsControl) >= 0 {
		return evidence{}, errors.New("control character in evidence identity")
	}

	return r, nil
}

func applyChartThroughput(g *chartGroup, r evidence, label string) error {
	if r.Exit == nil || *r.Exit != 0 {
		return nil
	}

	m := stress.FindStringSubmatch(r.Logs)
	if m == nil {
		return nil
	}

	usr, err := strconv.ParseFloat(m[3], 64)
	if err != nil {
		return err
	}

	sys, err := strconv.ParseFloat(m[4], 64)
	if err != nil {
		return err
	}

	if math.IsInf(usr+sys, 0) {
		return errors.New("CPU time overflow")
	}

	rate, err := strconv.ParseFloat(m[5], 64)
	if err != nil {
		return err
	}

	g.cpu[len(g.cpu)-1] = point{label: label, value: usr, extra: sys}
	g.throughput[len(g.throughput)-1] = point{label: label, value: rate}

	return nil
}

func applyChartThrottling(g *chartGroup, r evidence, label string) error {
	if (r.Before == nil) != (r.After == nil) {
		return errors.New("one-sided cgroup snapshots")
	}

	if r.Before == nil {
		return nil
	}

	a, err := stat(r.Before.CPUStat)
	if err != nil {
		return err
	}

	z, err := stat(r.After.CPUStat)
	if err != nil {
		return err
	}

	d := map[string]uint64{}
	if err := collectChartDeltas(a, z, d); err != nil {
		return err
	}

	if d["nr_periods"] > 0 {
		g.throttle[len(g.throttle)-1] = point{
			label: label,
			value: 100 * float64(d["nr_throttled"]) / float64(d["nr_periods"]),
		}
	}

	return nil
}

func recordChartEvidence(groups map[string]*chartGroup, seen map[string]bool, r evidence) error {
	if seen[r.ID] {
		return errors.New("duplicate evidence identity")
	}

	seen[r.ID] = true
	label := r.QoS + " / " + r.ID

	g := groups[r.Workload]
	if g == nil {
		g = &chartGroup{}
		groups[r.Workload] = g
	}

	g.cpu = append(g.cpu, point{label: label, missing: true})
	g.throughput = append(g.throughput, point{label: label, missing: true})

	g.throttle = append(g.throttle, point{label: label, missing: true})
	if err := applyChartThroughput(g, r, label); err != nil {
		return err
	}

	return applyChartThrottling(g, r, label)
}

func loadChartGroups(dir string) (map[string]*chartGroup, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	if len(paths) > 200 {
		return nil, errors.New("too many evidence files")
	}

	groups := map[string]*chartGroup{}
	seen := map[string]bool{}

	for _, p := range paths {
		if filepath.Base(p) == "summary.json" {
			continue
		}

		r, err := readChartEvidence(p)
		if err != nil {
			return nil, err
		}

		if err := recordChartEvidence(groups, seen, r); err != nil {
			return nil, err
		}
	}

	if len(groups) == 0 {
		return nil, errors.New("no individual Phase 2 evidence")
	}

	return groups, nil
}

func charts(dir string) (map[string][]byte, error) {
	groups, err := loadChartGroups(dir)
	if err != nil {
		return nil, err
	}

	output := map[string][]byte{}
	for workload, g := range groups {
		output[workload+"-throughput.svg"] = svg(workload+" throughput", "bogo ops/s", g.throughput, false)
		output[workload+"-cpu-time.svg"] = svg(workload+" CPU time", "seconds", g.cpu, true)
		output[workload+"-throttling.svg"] = svg(workload+" throttling", "%", g.throttle, false)
	}

	return output, nil
}

func collectChartDeltas(a, z, d map[string]uint64) error {
	for _, key := range []string{"nr_periods", "nr_throttled"} {
		x, xok := a[key]

		y, yok := z[key]
		if !xok || !yok || y < x {
			return fmt.Errorf("missing or reset counter %s", key)
		}

		d[key] = y - x
	}

	if d["nr_throttled"] > d["nr_periods"] {
		return errors.New("invalid period counts")
	}

	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase3-charts", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")

	output := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *output == "" {
		return errors.New("fresh output directory required")
	}

	files, err := charts(*dir)
	if err != nil {
		return err
	}

	if err := evidencefile.PublishDir(*output, files); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d SVG charts\n", len(files))

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase3-charts:", err)
		os.Exit(1)
	}
}
