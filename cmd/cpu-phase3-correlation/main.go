// Command cpu-phase3-correlation compares historical CPU and BPF observations.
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
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type cgroup struct {
	CPUStat string `json:"cpu_stat"`
}
type evidence struct {
	ID       string   `json:"experiment_id"`
	Workload string   `json:"workload_type"`
	QoS      string   `json:"qos_class"`
	Exit     *int     `json:"workload_exit_code"`
	Duration *float64 `json:"duration_seconds"`
	Before   *cgroup  `json:"baseline_cgroup"`
	After    *cgroup  `json:"final_cgroup"`
}
type bpf struct {
	Throttle *struct {
		Events  *uint64  `json:"total_events"`
		Average *float64 `json:"avg_duration_us"`
	} `json:"throttle"`
	Latency *struct {
		Average *float64 `json:"avg_latency_us"`
	} `json:"latency"`
	Switches *struct {
		Involuntary *uint64 `json:"involuntary"`
	} `json:"context_switches"`
}
type observation struct {
	ID              string   `json:"experiment_id"`
	Workload        string   `json:"workload"`
	QoS             string   `json:"qos"`
	Exit            *int     `json:"exit_code"`
	Duration        *float64 `json:"duration_seconds"`
	CPUUse          *float64 `json:"cpu_use_seconds"`
	ThrottleRatio   *float64 `json:"throttled_period_ratio"`
	ThrottleSeconds *float64 `json:"throttled_seconds"`
	BPF             *bpf     `json:"bpf_unqualified,omitempty"`
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,255}$`)

func invalidCorrelationDuration(d *float64) bool {
	return d != nil && (*d <= 0 || math.IsInf(*d, 0) || math.IsNaN(*d))
}

func readCorrelationEvidence(path string, seen map[string]bool) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var r evidence
	if err := json.Unmarshal(raw, &r); err != nil {
		return evidence{}, err
	}

	if !idPattern.MatchString(r.ID) || r.Workload == "" || r.QoS == "" || seen[r.ID] {
		return evidence{}, errors.New("invalid or duplicate experiment identity")
	}

	seen[r.ID] = true
	if invalidCorrelationDuration(r.Duration) {
		return evidence{}, errors.New("invalid duration")
	}

	return r, nil
}

func correlationCounterDeltas(id string, a, z map[string]uint64) (map[string]uint64, error) {
	d := map[string]uint64{}

	for _, key := range []string{"usage_usec", "throttled_usec", "nr_periods", "nr_throttled"} {
		x, xok := a[key]

		y, yok := z[key]
		if !xok || !yok || y < x {
			return nil, fmt.Errorf("%s: missing or reset %s", id, key)
		}

		d[key] = y - x
	}

	if d["nr_throttled"] > d["nr_periods"] {
		return nil, errors.New("invalid period counts")
	}

	return d, nil
}

func applyCorrelationCgroup(v *observation, r evidence) error {
	if (r.Before == nil) != (r.After == nil) {
		return errors.New("one-sided cgroup snapshots")
	}

	if r.Before == nil {
		return nil
	}

	a, err := cgroupstats.Parse(strings.NewReader(r.Before.CPUStat))
	if err != nil {
		return err
	}

	z, err := cgroupstats.Parse(strings.NewReader(r.After.CPUStat))
	if err != nil {
		return err
	}

	d, err := correlationCounterDeltas(r.ID, a, z)
	if err != nil {
		return err
	}

	usage := float64(d["usage_usec"]) / 1e6
	throttled := float64(d["throttled_usec"]) / 1e6
	v.CPUUse = &usage
	v.ThrottleSeconds = &throttled

	if d["nr_periods"] > 0 {
		ratio := float64(d["nr_throttled"]) / float64(d["nr_periods"])
		v.ThrottleRatio = &ratio
	}

	return nil
}

func validateCorrelationBPF(trace *bpf) error {
	var values []*float64
	if trace.Throttle != nil {
		values = append(values, trace.Throttle.Average)
	}

	if trace.Latency != nil {
		values = append(values, trace.Latency.Average)
	}

	for _, x := range values {
		if x != nil && (*x < 0 || math.IsNaN(*x) || math.IsInf(*x, 0)) {
			return errors.New("invalid BPF metric")
		}
	}

	return nil
}

func readCorrelationBPF(bpfDir, id string) (*bpf, error) {
	if bpfDir == "" {
		return nil, nil
	}

	path := filepath.Join(bpfDir, id+"-bpf.json")

	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}

	var trace bpf
	if err := json.Unmarshal(raw, &trace); err != nil {
		return nil, err
	}

	if err := validateCorrelationBPF(&trace); err != nil {
		return nil, err
	}

	return &trace, nil
}

func collectCorrelationRows(paths []string, bpfDir string) ([]observation, error) {
	seen := map[string]bool{}

	var rows []observation

	for _, path := range paths {
		if filepath.Base(path) == "summary.json" {
			continue
		}

		r, err := readCorrelationEvidence(path, seen)
		if err != nil {
			return nil, err
		}

		v := observation{ID: r.ID, Workload: r.Workload, QoS: r.QoS, Exit: r.Exit, Duration: r.Duration}
		if err := applyCorrelationCgroup(&v, r); err != nil {
			return nil, err
		}

		bpfTrace, err := readCorrelationBPF(bpfDir, r.ID)
		if err != nil {
			return nil, err
		}

		v.BPF = bpfTrace
		rows = append(rows, v)
	}

	return rows, nil
}

func read(evidenceDir, bpfDir string) ([]observation, error) {
	paths, err := filepath.Glob(filepath.Join(evidenceDir, "*.json"))
	if err != nil {
		return nil, err
	}

	if len(paths) > 200 {
		return nil, errors.New("too many evidence files")
	}

	rows, err := collectCorrelationRows(paths, bpfDir)
	if err != nil {
		return nil, err
	}

	if len(rows) == 0 {
		return nil, errors.New("no individual Phase 2 evidence")
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	return rows, nil
}

func value(x *float64) string {
	if x == nil {
		return statusUnavailable
	}

	return fmt.Sprintf("%.3f", *x)
}

func md(s string) string {
	return strings.NewReplacer("\\", "\\\\", "|", "\\|", "[", "\\[", "]", "\\]", "(", "\\(", ")", "\\)", "!", "\\!", "`", "\\`", "\n", " ", "\r", " ").
		Replace(html.EscapeString(s))
}

func count(x *uint64) string {
	if x == nil {
		return statusUnavailable
	}

	return strconv.FormatUint(*x, 10)
}

func artifacts(rows []observation) (map[string][]byte, error) {
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return nil, err
	}

	data = append(data, '\n')

	var report, svg strings.Builder
	report.WriteString(
		"# Phase 3 historical comparison\n\nCPU values are paired counter deltas. BPF records are unqualified: identity continuity, collection coverage and loss were not verified here. These descriptive observations do not establish correlation or causality. Missing values are unavailable.\n\n| run | workload | QoS | CPU seconds | throttled seconds | throttled-period ratio | BPF events | BPF throttle mean (us) | BPF latency mean (us) | involuntary switches |\n|---|---|---|---:|---:|---:|---:|---:|---:|---:|\n",
	)

	height := 120 + len(rows)*48
	fmt.Fprintf(
		&svg,
		`<svg xmlns="http://www.w3.org/2000/svg" width="1000" height="%d" viewBox="0 0 1000 %d" role="img"><title>Throttled periods by run</title><rect width="1000" height="%d" fill="white"/><text x="30" y="35">Throttled-period ratio (paired counters; descriptive only)</text>`,
		height,
		height,
		height,
	)

	for i, r := range rows {
		events, duration, latency, switches := statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable

		if r.BPF != nil {
			if r.BPF.Throttle != nil {
				events = count(r.BPF.Throttle.Events)
				duration = value(r.BPF.Throttle.Average)
			}

			if r.BPF.Latency != nil {
				latency = value(r.BPF.Latency.Average)
			}

			if r.BPF.Switches != nil {
				switches = count(r.BPF.Switches.Involuntary)
			}
		}

		fmt.Fprintf(
			&report,
			"| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			md(r.ID),
			md(r.Workload),
			md(r.QoS),
			value(r.CPUUse),
			value(r.ThrottleSeconds),
			value(r.ThrottleRatio),
			events,
			duration,
			latency,
			switches,
		)
		label := []rune(r.ID)

		short := r.ID
		if len(label) > 34 {
			short = string(label[:14]) + "..." + string(label[len(label)-14:])
		}

		y := 85 + i*48
		fmt.Fprintf(
			&svg,
			`<text x="20" y="%d"><title>%s</title>%s</text>`,
			y+15,
			html.EscapeString(r.ID),
			html.EscapeString(short),
		)

		if r.ThrottleRatio == nil {
			fmt.Fprintf(&svg, `<text x="350" y="%d">NOT MEASURED</text>`, y+15)
		} else {
			fmt.Fprintf(&svg, `<rect x="350" y="%d" width="%.2f" height="20" fill="#287da1"/><text x="880" y="%d">%.1f%%</text>`, y, *r.ThrottleRatio*500, y+15, *r.ThrottleRatio*100)
		}
	}

	svg.WriteString(`</svg>`)

	return map[string][]byte{
		"correlation-data.json": data,
		"analysis-report.md":    []byte(report.String()),
		"throttled-periods.svg": []byte(svg.String()),
	}, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase3-correlation", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	evidenceDir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")
	bpfDir := f.String("bpf-dir", "", "")

	output := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *output == "" {
		return errors.New("fresh output directory required")
	}

	rows, err := read(*evidenceDir, *bpfDir)
	if err != nil {
		return err
	}

	files, err := artifacts(rows)
	if err != nil {
		return err
	}

	if err := evidencefile.PublishDir(*output, files); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d descriptive observations\n", len(rows))

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase3-correlation:", err)
		os.Exit(1)
	}
}
