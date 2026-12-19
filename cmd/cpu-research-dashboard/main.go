// Command cpu-research-dashboard renders historical observations offline.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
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
type phase2 struct {
	ID       string  `json:"experiment_id"`
	Workload string  `json:"workload_type"`
	QoS      string  `json:"qos_class"`
	Exit     *int    `json:"workload_exit_code"`
	Logs     string  `json:"workload_logs"`
	Before   *cgroup `json:"baseline_cgroup"`
	After    *cgroup `json:"final_cgroup"`
}
type phase4 struct {
	ID       string `json:"experiment_id"`
	Workload string `json:"workload_type"`
	Config   struct {
		Name  string `json:"name"`
		Limit string `json:"limit"`
	} `json:"test_config"`
	Exit        *int              `json:"workload_exit_code"`
	Before      map[string]uint64 `json:"baseline_cgroup"`
	After       map[string]uint64 `json:"final_cgroup"`
	Performance *struct {
		Rate *float64 `json:"bogo_ops_per_sec_real"`
	} `json:"performance"`
}
type row struct {
	Phase, ID, Workload, Setting, Rate, Throttle string
	Width                                        float64
	HasRate                                      bool
}

var stress = regexp.MustCompile(`cpu\s+[0-9]+\s+[0-9.]+\s+[0-9.]+\s+[0-9.]+\s+([0-9.]+)\s+[0-9.]+`)

const pageHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>CPU research observations</title><style>body{font-family:sans-serif;max-width:76rem;margin:auto;padding:2rem;color:#17233b}table{border-collapse:collapse;width:100%}td,th{padding:.6rem;border-bottom:1px solid #ccd;text-align:left}.bar{height:1rem;background:#287da1}</style></head><body><h1>CPU research observations</h1><p>Historical Phase 2 and Phase 4 records are shown separately. Missing observations are unavailable. Configured limits are inputs, not verified quota readback; these records do not establish causal effects.</p><table><thead><tr><th>Phase</th><th>Run</th><th>Workload</th><th>QoS or configured limit</th><th>Successful throughput (bogo ops/s)</th><th>Relative within phase and workload</th><th>Paired throttled-period ratio</th></tr></thead><tbody>{{range .}}<tr><td>{{.Phase}}</td><td>{{.ID}}</td><td>{{.Workload}}</td><td>{{.Setting}}</td><td>{{.Rate}}</td><td>{{if .HasRate}}<div class="bar" style="width:{{printf "%.2f" .Width}}%"></div>{{else}}unavailable{{end}}</td><td>{{.Throttle}}</td></tr>{{end}}</tbody></table><p>Throttled periods and throttled time are different quantities. Do not compare unlike workloads as if their rates were interchangeable.</p></body></html>`

func ratio(a, z map[string]uint64) (string, error) {
	if (len(a) == 0) != (len(z) == 0) {
		return "", errors.New("one-sided cgroup snapshots")
	}
	if len(a) == 0 {
		return statusUnavailable, nil
	}
	for _, key := range []string{"usage_usec", "throttled_usec", "nr_periods", "nr_throttled"} {
		x, xok := a[key]
		y, yok := z[key]
		if !xok || !yok || y < x {
			return "", fmt.Errorf("missing or reset %s", key)
		}
	}
	periods := z["nr_periods"] - a["nr_periods"]
	if periods == 0 {
		if z["nr_throttled"] != a["nr_throttled"] {
			return "", errors.New("invalid period counts")
		}
		return statusUnavailable, nil
	}
	delta, err := cgroupstats.Delta(a, z)
	if err != nil {
		return "", err
	}
	v, ok := delta["throttled_period_ratio"].(float64)
	if !ok {
		return "", errors.New("invalid throttled ratio")
	}
	return fmt.Sprintf("%.1f%%", 100*v), nil
}

func readDir(dir, phase string) ([]row, error) {
	if dir == "" {
		return nil, nil
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(paths) > 200 {
		return nil, errors.New("too many evidence files")
	}
	var rows []row
	seen := map[string]bool{}
	for _, p := range paths {
		if filepath.Base(p) == "summary.json" || filepath.Base(p) == "throttling-summary.json" {
			continue
		}
		raw, e := evidencefile.ReadJSON(p, 8<<20)
		if e != nil {
			return nil, e
		}
		v := row{Phase: phase, Rate: statusUnavailable, Throttle: statusUnavailable}
		var rate *float64
		if phase == "Phase 2" {
			var r phase2
			if e := json.Unmarshal(raw, &r); e != nil {
				return nil, e
			}
			if r.ID == "" || r.Workload == "" || r.QoS == "" {
				return nil, errors.New("missing Phase 2 identity")
			}
			v.ID, v.Workload, v.Setting = r.ID, r.Workload, r.QoS
			if r.Exit != nil && *r.Exit == 0 {
				if m := stress.FindStringSubmatch(r.Logs); m != nil {
					n, e := strconv.ParseFloat(m[1], 64)
					if e != nil {
						return nil, e
					}
					rate = &n
				}
			}
			if (r.Before == nil) != (r.After == nil) {
				return nil, errors.New("one-sided cgroup snapshots")
			}
			if r.Before != nil {
				a, e := cgroupstats.Parse(strings.NewReader(r.Before.CPUStat))
				if e != nil {
					return nil, e
				}
				z, e := cgroupstats.Parse(strings.NewReader(r.After.CPUStat))
				if e != nil {
					return nil, e
				}
				v.Throttle, e = ratio(a, z)
				if e != nil {
					return nil, e
				}
			}
		} else {
			var r phase4
			if e := json.Unmarshal(raw, &r); e != nil {
				return nil, e
			}
			if r.ID == "" || r.Workload == "" || r.Config.Name == "" || r.Config.Limit == "" {
				return nil, errors.New("missing Phase 4 identity")
			}
			v.ID, v.Workload, v.Setting = r.ID, r.Workload, r.Config.Name+" ("+r.Config.Limit+")"
			if r.Exit != nil && *r.Exit == 0 && r.Performance != nil {
				rate = r.Performance.Rate
			}
			v.Throttle, e = ratio(r.Before, r.After)
			if e != nil {
				return nil, e
			}
		}
		if seen[v.ID] {
			return nil, errors.New("duplicate run identity")
		}
		seen[v.ID] = true
		if rate != nil {
			if *rate < 0 || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
				return nil, errors.New("invalid throughput")
			}
			v.Rate = fmt.Sprintf("%.2f", *rate)
			v.HasRate = true
			v.Width = *rate
		}
		rows = append(rows, v)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: no individual evidence", phase)
	}
	return rows, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-research-dashboard", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	p2 := f.String("phase2-dir", "", "")
	p4 := f.String("phase4-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*p2 == "" && *p4 == "") {
		return errors.New("at least one evidence directory required")
	}
	a, err := readDir(*p2, "Phase 2")
	if err != nil {
		return err
	}
	b, err := readDir(*p4, "Phase 4")
	if err != nil {
		return err
	}
	rows := a
	rows = append(rows, b...)
	if len(rows) == 0 {
		return errors.New("no individual evidence")
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Phase != rows[j].Phase {
			return rows[i].Phase < rows[j].Phase
		}
		return rows[i].ID < rows[j].ID
	})
	maxValue := map[string]float64{}
	for _, r := range rows {
		key := r.Phase + "\x00" + r.Workload
		if r.HasRate && r.Width > maxValue[key] {
			maxValue[key] = r.Width
		}
	}
	for i := range rows {
		key := rows[i].Phase + "\x00" + rows[i].Workload
		if maxValue[key] > 0 {
			rows[i].Width = 100 * rows[i].Width / maxValue[key]
		} else {
			rows[i].Width = 0
		}
	}
	var buf bytes.Buffer
	page, err := template.New("dashboard").Parse(pageHTML)
	if err != nil {
		return err
	}
	if err := page.Execute(&buf, rows); err != nil {
		return err
	}
	n, err := out.Write(buf.Bytes())
	if err == nil && n != buf.Len() {
		return io.ErrShortWrite
	}
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-research-dashboard:", err)
		os.Exit(1)
	}
}
