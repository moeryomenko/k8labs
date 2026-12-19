package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"math"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type dashboardRow struct {
	Workload, QoS string
	Samples       int
	Average       string
	Width         float64
}

const dashboardHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>CPU limits: Phase 2 evidence</title><style>body{font-family:sans-serif;max-width:70rem;margin:auto;padding:2rem;color:#17233b}table{border-collapse:collapse;width:100%}td,th{padding:.6rem;border-bottom:1px solid #ccd;text-align:left}.bar{height:1rem;background:#277da1}.missing{color:#555}</style></head><body><h1>CPU limits: Phase 2 evidence</h1><p>UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established. Averages include only successful runs with a parsed stress-ng rate; missing data are unavailable.</p><table><thead><tr><th>Workload</th><th>QoS</th><th>Included runs</th><th>Average bogo ops/s</th><th>Relative magnitude</th></tr></thead><tbody>{{range .}}<tr><td>{{.Workload}}</td><td>{{.QoS}}</td><td>{{.Samples}}</td><td>{{.Average}}</td><td>{{if .Samples}}<div class="bar" style="width:{{printf "%.2f" .Width}}%"></div>{{else}}<span class="missing">unavailable</span>{{end}}</td></tr>{{end}}</tbody></table></body></html>`

func dashboard(dir string, out io.Writer) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	type group struct {
		workload, qos string
		sum           float64
		count         int
	}
	groups := map[string]*group{}
	qualification := ""
	for _, p := range paths {
		if filepath.Base(p) == summaryJsonFile {
			continue
		}
		raw, e := evidencefile.ReadJSON(p, 8<<20)
		if e != nil {
			return e
		}
		var row evidence
		if e = json.Unmarshal(raw, &row); e != nil {
			return fmt.Errorf("%s: %w", p, e)
		}
		if row.Workload == "" || row.QoS == "" || row.ID == "" || !validQualification(row.Qualification) {
			return errors.New("missing evidence identity")
		}
		kind := "historical"
		if row.Qualification != "" {
			kind = "unqualified"
		}
		if qualification != "" && qualification != kind {
			return errors.New("cannot aggregate fixture and historical evidence together")
		}
		qualification = kind
		key := row.Workload + "\x00" + row.QoS
		g := groups[key]
		if g == nil {
			g = &group{workload: row.Workload, qos: row.QoS}
			groups[key] = g
		}
		if row.Exit == nil || *row.Exit != 0 {
			continue
		}
		m := stress.FindStringSubmatch(row.Logs)
		if m == nil {
			continue
		}
		v, e := strconv.ParseFloat(m[5], 64)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return errors.New("invalid throughput")
		}
		g.sum += v
		if math.IsInf(g.sum, 0) {
			return errors.New("throughput overflow")
		}
		g.count++
	}
	if len(groups) == 0 {
		return errors.New("no individual Phase 2 evidence")
	}
	keys := make([]string, 0, len(groups))
	maxValue := 0.0
	for k, g := range groups {
		keys = append(keys, k)
		if g.count > 0 {
			maxValue = math.Max(maxValue, g.sum/float64(g.count))
		}
	}
	sort.Strings(keys)
	rows := make([]dashboardRow, 0, len(keys))
	for _, k := range keys {
		g := groups[k]
		r := dashboardRow{Workload: g.workload, QoS: g.qos, Samples: g.count, Average: statusUnavailable}
		if g.count > 0 {
			avg := g.sum / float64(g.count)
			r.Average = fmt.Sprintf("%.2f", avg)
			if maxValue > 0 {
				r.Width = 100 * avg / maxValue
			}
		}
		rows = append(rows, r)
	}
	tmpl, err := template.New("dashboard").Parse(dashboardHTML)
	if err != nil {
		return err
	}
	return tmpl.Execute(out, rows)
}

func dashboardCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	return dashboard(*dir, out)
}
