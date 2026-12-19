// sched-core-delta-analysis reduces historical scheduler campaign captures.
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
)

type spec struct {
	analysis.DeltaSpec
	Feature   string `json:"feature"`
	Rationale string `json:"rationale"`
}
type result struct {
	Scenario        string               `json:"scenario"`
	Group           string               `json:"group"`
	Metric          string               `json:"metric"`
	Feature         string               `json:"feature"`
	Expected        string               `json:"expected"`
	Direction       string               `json:"direction"`
	Control         string               `json:"control"`
	Treatment       string               `json:"treatment"`
	Blocks          int                  `json:"blocks"`
	ControlMedian   *float64             `json:"control_median"`
	TreatmentMedian *float64             `json:"treatment_median"`
	Ratio           *float64             `json:"ratio"`
	OrientedRatio   *float64             `json:"oriented_ratio"`
	CILow           *float64             `json:"ci_low"`
	CIHigh          *float64             `json:"ci_high"`
	Decision        string               `json:"decision"`
	Status          string               `json:"status"`
	Rationale       string               `json:"rationale"`
	PerBlock        []analysis.DeltaPair `json:"per_block"`
}
type summary struct {
	RunID            string            `json:"run_id"`
	Blocks           []string          `json:"blocks"`
	Results          []result          `json:"results"`
	Warnings         []string          `json:"warnings"`
	Metadata         map[string]string `json:"metadata"`
	Scope            string            `json:"scope"`
	CampaignEligible bool              `json:"campaign_eligible"`
}

func systemTable(rows []map[string]any, blocks map[string]bool) []map[string]any {
	systemMetrics := []string{
		"steal_pct_total",
		"steal_pct_busy",
		"preferred_min",
		"preferred_changes",
		"ctxt_per_s",
		"pingpong_non_preferred_migrations",
	}
	type key struct{ arm, scenario string }
	groups := map[key]map[string][]float64{}
	for _, row := range rows {
		if !blocks[str(row, blockLabel)] {
			continue
		}
		k := key{str(row, fieldArm), str(row, scenarioLabel)}
		for _, name := range systemMetrics {
			if strings.HasPrefix(name, "preferred") && str(row, "preferred_first") == "" {
				continue
			}
			v, ok := row[name].(float64)
			if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if groups[k] == nil {
				groups[k] = map[string][]float64{}
			}
			groups[k][name] = append(groups[k][name], v)
		}
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].arm == keys[j].arm {
			return keys[i].scenario < keys[j].scenario
		}
		return keys[i].arm < keys[j].arm
	})
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		row := map[string]any{fieldArm: k.arm, scenarioLabel: k.scenario}
		for _, name := range systemMetrics {
			v := groups[k][name]
			if len(v) == 0 {
				row[name] = nil
				continue
			}
			sort.Float64s(v)
			mid := len(v) / 2
			if len(v)%2 == 1 {
				row[name] = v[mid]
			} else {
				row[name] = (v[mid-1] + v[mid]) / 2
			}
		}
		out = append(out, row)
	}
	return out
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }

type facts struct {
	profiles map[string]bool
	nodes    map[string]map[string]bool
	kernels  map[string]bool
}

func load(dir string) ([]analysis.DeltaRow, []map[string]any, *facts, error) {
	paths, e := filepath.Glob(filepath.Join(dir, "block-*", "*", "run.json"))
	if e != nil {
		return nil, nil, nil, e
	}
	sort.Strings(paths)
	var rows []analysis.DeltaRow
	var systems []map[string]any
	observed := &facts{profiles: map[string]bool{}, nodes: map[string]map[string]bool{}, kernels: map[string]bool{}}
	for _, p := range paths {
		data, e := os.ReadFile(p)
		if e != nil {
			return nil, nil, nil, e
		}
		var meta map[string]any
		if e := json.Unmarshal(data, &meta); e != nil {
			return nil, nil, nil, e
		}
		profile := str(meta, "profile")
		if profile != "" {
			observed.profiles[profile] = true
		}
		arm := str(meta, fieldArm)
		if arm == "" {
			arm = filepath.Base(filepath.Dir(p))
		}
		block := str(meta, blockLabel)
		if block == "" {
			block = strings.TrimPrefix(filepath.Base(filepath.Dir(filepath.Dir(p))), "block-")
		}
		f, e := os.Open(filepath.Join(filepath.Dir(p), "matrix.jsonl"))
		if e != nil {
			return nil, nil, nil, e
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 4096), 1<<20)
		for scan.Scan() {
			if len(bytes.TrimSpace(scan.Bytes())) == 0 {
				continue
			}
			var row map[string]any
			if e = json.Unmarshal(scan.Bytes(), &row); e != nil {
				_ = f.Close()
				return nil, nil, nil, e
			}
			if str(row, fieldArm) == "" {
				row[fieldArm] = arm
			}
			if str(row, blockLabel) == "" {
				row[blockLabel] = block
			}
			if str(row, "kind") == "system" || str(row, fieldGroup) == "system" {
				systems = append(systems, row)
				continue
			}
			rowArm, node, kernel := str(row, fieldArm), str(row, "node"), str(row, "kernel")
			if observed.nodes[rowArm] == nil {
				observed.nodes[rowArm] = map[string]bool{}
			}
			observed.nodes[rowArm][node] = true
			observed.kernels[kernel] = true
			rep, ok := row["rep"].(float64)
			if !ok || rep < 1 || rep != math.Trunc(rep) {
				_ = f.Close()
				return nil, nil, nil, errors.New("invalid repetition")
			}
			r := analysis.DeltaRow{
				Block:      str(row, blockLabel),
				Arm:        str(row, fieldArm),
				Scenario:   str(row, scenarioLabel),
				Group:      str(row, fieldGroup),
				Repetition: int(rep),
				Metrics:    map[string]float64{},
			}
			for key, value := range row {
				if n, ok := value.(float64); ok {
					r.Metrics[key] = n
				}
			}
			rows = append(rows, r)
		}
		if e = scan.Err(); e != nil {
			_ = f.Close()
			return nil, nil, nil, e
		}
		if e := f.Close(); e != nil {
			return nil, nil, nil, e
		}
	}
	return rows, systems, observed, nil
}

func fmtNum(v *float64, n int) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 102, n, 64)
}

func run(dir, out string, resamples int, seed uint32) error {
	if resamples < 1 || resamples > 1000000 {
		return errors.New("invalid bootstrap count")
	}
	rows, systems, observed, e := load(dir)
	if e != nil {
		return e
	}
	if len(rows) == 0 {
		return errors.New("no matrix rows")
	}
	campaign := map[string]any{}
	if raw, e := os.ReadFile(filepath.Join(dir, "campaign.json")); e == nil {
		if e := json.Unmarshal(raw, &campaign); e != nil {
			return e
		}
	}
	id := str(campaign, "run_id")
	if id == "" {
		id = filepath.Base(dir)
	}
	catalog, e := scenarios.DeltaMetrics()
	if e != nil {
		return e
	}
	specs := make([]spec, 0, len(catalog))
	for i := range catalog {
		m := &catalog[i]
		specs = append(
			specs,
			spec{
				DeltaSpec: analysis.DeltaSpec{
					Scenario:  m.Scenario,
					Group:     m.Group,
					Metric:    m.Metric,
					Direction: m.Direction,
					Expected:  m.Expected,
					Contrast:  m.Contrast,
				},
				Feature:   m.Feature,
				Rationale: m.Rationale,
			},
		)
	}
	scenariosList := map[string]bool{}
	blocks := map[string]bool{}
	for _, row := range rows {
		scenariosList[row.Scenario] = true
		blocks[row.Block] = true
	}
	names := make([]string, 0, len(blocks))
	for b := range blocks {
		if b != "" {
			names = append(names, b)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return errors.New("no block identifiers")
	}
	s := summary{
		RunID:            id,
		Blocks:           names,
		Results:          []result{},
		Warnings:         []string{},
		Metadata:         map[string]string{},
		Scope:            "historical-unverified",
		CampaignEligible: false,
	}
	if len(names) < 3 {
		s.Warnings = append(s.Warnings, "Pilot only: fewer than three blocks; no confirmatory verdict.")
	}
	if observed.profiles["pilot"] {
		s.Warnings = append(s.Warnings, "Pilot profile: no verdict is claimed.")
	}
	if len(observed.nodes[stockLabel]) > 0 && len(observed.nodes[modeCustom]) > 0 {
		a, b := observed.nodes[stockLabel], observed.nodes[modeCustom]
		equal := len(a) == len(b)
		for node := range a {
			if !b[node] {
				equal = false
			}
		}
		if !equal {
			s.Warnings = append(s.Warnings, "Cross-node campaign: kernel is confounded with VM identity and host placement.")
		}
	}
	stealSeen, changed := false, false
	for _, row := range systems {
		if str(row, scenarioLabel) == "steal" {
			stealSeen = true
			if n, ok := row["preferred_changes"].(float64); ok && n > 0 {
				changed = true
			}
		}
	}
	if stealSeen && !changed {
		s.Warnings = append(
			s.Warnings,
			"The steal scenario did not observe a preferred-mask transition; the governor was not exercised.",
		)
	}
	nodes, kernels := map[string]bool{}, []string{}
	for _, values := range observed.nodes {
		for node := range values {
			nodes[node] = true
		}
	}
	for kernel := range observed.kernels {
		kernels = append(kernels, kernel)
	}
	sort.Strings(kernels)
	nodeNames := make([]string, 0, len(nodes))
	for node := range nodes {
		nodeNames = append(nodeNames, node)
	}
	sort.Strings(nodeNames)
	s.Metadata["nodes"] = strings.Join(nodeNames, ", ")
	s.Metadata["kernels"] = strings.Join(kernels, ", ")
	for i := range specs {
		sp := &specs[i]
		if !scenariosList[sp.Scenario] {
			continue
		}
		if sp.Expected == "" {
			sp.Expected = "descriptive"
		}
		if sp.Contrast == "" {
			if sp.Scenario == "steal" {
				sp.Contrast = "governor"
			} else {
				sp.Contrast = "kernel"
			}
		}
		control, treatment := stockLabel, modeCustom
		if sp.Contrast == "governor" {
			control, treatment = "custom-nogov", modeCustomGov
		}
		subset := make([]analysis.DeltaRow, 0, len(rows))
		present := map[string]bool{}
		for _, r := range rows {
			if r.Arm == control || r.Arm == treatment {
				subset = append(subset, r)
				if r.Scenario == sp.Scenario && r.Group == sp.Group {
					present[r.Block] = true
				}
			}
		}
		for _, b := range names {
			if !present[b] {
				subset = append(
					subset,
					analysis.DeltaRow{
						Block:      b,
						Arm:        control,
						Scenario:   sp.Scenario,
						Group:      sp.Group,
						Repetition: 1,
						Metrics:    map[string]float64{},
					},
				)
			}
		}
		r, e := analysis.AnalyzeDeltaWithResamples(subset, sp.DeltaSpec, seed, resamples)
		if e != nil {
			return e
		}
		if observed.profiles["pilot"] && sp.Expected != "descriptive" {
			r.Decision = "inconclusive"
			r.Status = "INCONCLUSIVE"
		}
		s.Results = append(
			s.Results,
			result{
				sp.Scenario,
				sp.Group,
				sp.Metric,
				sp.Feature,
				sp.Expected,
				sp.Direction,
				r.Control,
				r.Treatment,
				len(r.Pairs),
				r.ControlMedian,
				r.TreatmentMedian,
				r.Ratio,
				r.OrientedRatio,
				r.CILow,
				r.CIHigh,
				r.Decision,
				r.Status,
				sp.Rationale,
				r.Pairs,
			},
		)
	}
	if e := os.MkdirAll(out, 0o755); e != nil {
		return e
	}
	raw, e := json.MarshalIndent(s, "", "  ")
	if e != nil {
		return e
	}
	if e := os.WriteFile(filepath.Join(out, "summary.json"), append(raw, 10), 0o600); e != nil {
		return e
	}
	f, e := os.Create(filepath.Join(out, "summary.csv"))
	if e != nil {
		return e
	}
	w := csv.NewWriter(f)
	e = w.Write(
		[]string{
			scenarioLabel,
			fieldGroup,
			"metric",
			"feature",
			"expected",
			"direction",
			"control",
			"treatment",
			"blocks",
			"control_median",
			"treatment_median",
			"ratio",
			"oriented_ratio",
			"ci_low",
			"ci_high",
			"decision",
			"status",
		},
	)
	for i := range s.Results {
		r := &s.Results[i]
		if e != nil {
			break
		}
		e = w.Write(
			[]string{
				r.Scenario,
				r.Group,
				r.Metric,
				r.Feature,
				r.Expected,
				r.Direction,
				r.Control,
				r.Treatment,
				strconv.Itoa(r.Blocks),
				fmtNum(r.ControlMedian, 4),
				fmtNum(r.TreatmentMedian, 4),
				fmtNum(r.Ratio, 6),
				fmtNum(r.OrientedRatio, 6),
				fmtNum(r.CILow, 6),
				fmtNum(r.CIHigh, 6),
				r.Decision,
				r.Status,
			},
		)
	}
	w.Flush()
	if e == nil {
		e = w.Error()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	var md strings.Builder
	fmt.Fprintf(
		&md,
		"# Scheduler delta\n\n- Run: `%s`\n- Blocks: %s\n- Historical input: provenance unverified; not campaign eligible.\n",
		s.RunID,
		strings.Join(names, ", "),
	)
	for _, warning := range s.Warnings {
		fmt.Fprintf(&md, "- %s\n", warning)
	}
	fmt.Fprintln(
		&md,
		"\n| scenario | group | metric | control | treatment | ratio | decision | status |\n|---|---|---|---:|---:|---:|---|---|",
	)
	for i := range s.Results {
		r := &s.Results[i]
		fmt.Fprintf(
			&md,
			"| %s | %s | %s | %s | %s | %s | %s | %s |\n",
			r.Scenario,
			r.Group,
			r.Metric,
			fmtNum(r.ControlMedian, 2),
			fmtNum(r.TreatmentMedian, 2),
			fmtNum(r.Ratio, 3),
			r.Decision,
			r.Status,
		)
	}
	fmt.Fprintln(
		&md,
		"\n## System observations\n\nMedians are descriptive and have not been independently verified; missing preferred-mask observations remain null.",
	)
	for _, r := range systemTable(systems, blocks) {
		b, _ := json.Marshal(r)
		fmt.Fprintf(&md, "\n- `%s`\n", b)
	}
	return os.WriteFile(filepath.Join(out, "summary.md"), []byte(md.String()), 0o600)
}

func checkedSeed(seed uint) (uint32, error) {
	if seed > math.MaxUint32 {
		return 0, errors.New("seed exceeds uint32")
	}
	return uint32(seed), nil
}

func main() {
	dir := flag.String("run-dir", "", "")
	out := flag.String("output-dir", "", "")
	resamples := flag.Int("resamples", 10000, "")
	seed := flag.Uint("seed", 20261024, "")
	flag.Parse()
	seedValue, seedErr := checkedSeed(*seed)
	if *dir == "" || seedErr != nil {
		fmt.Fprintln(os.Stderr, "invalid run directory or seed")
		os.Exit(2)
	}
	if *out == "" {
		*out = filepath.Join(*dir, "analysis")
	}
	if err := run(*dir, *out, *resamples, seedValue); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
