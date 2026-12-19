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

type systemKey struct{ arm, scenario string }

func systemMetricNames() []string {
	return []string{
		"steal_pct_total",
		"steal_pct_busy",
		"preferred_min",
		"preferred_changes",
		"ctxt_per_s",
		"pingpong_non_preferred_migrations",
	}
}

func systemTable(rows []map[string]any, blocks map[string]bool) []map[string]any {
	names := systemMetricNames()
	groups := collectSystemMetrics(rows, blocks, names)

	keys := make([]systemKey, 0, len(groups))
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
		out = append(out, buildSystemRow(k, groups[k], names))
	}

	return out
}

func collectSystemMetrics(
	rows []map[string]any,
	blocks map[string]bool,
	names []string,
) map[systemKey]map[string][]float64 {
	groups := map[systemKey]map[string][]float64{}

	for _, row := range rows {
		if !blocks[str(row, blockLabel)] {
			continue
		}

		k := systemKey{str(row, fieldArm), str(row, scenarioLabel)}
		appendSystemMetrics(groups, k, row, names)
	}

	return groups
}

func appendSystemMetrics(
	groups map[systemKey]map[string][]float64,
	k systemKey,
	row map[string]any,
	names []string,
) {
	for _, name := range names {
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

func buildSystemRow(k systemKey, metrics map[string][]float64, names []string) map[string]any {
	row := map[string]any{fieldArm: k.arm, scenarioLabel: k.scenario}
	for _, name := range names {
		row[name] = medianValue(metrics[name])
	}

	return row
}

func medianValue(values []float64) any {
	if len(values) == 0 {
		return nil
	}

	sort.Float64s(values)

	mid := len(values) / 2
	if len(values)%2 == 1 {
		return values[mid]
	}

	return (values[mid-1] + values[mid]) / 2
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

	var (
		rows    []analysis.DeltaRow
		systems []map[string]any
	)

	observed := &facts{profiles: map[string]bool{}, nodes: map[string]map[string]bool{}, kernels: map[string]bool{}}
	for _, p := range paths {
		arm, block, err := readRunMetadata(p, observed)
		if err != nil {
			return nil, nil, nil, err
		}

		fileRows, fileSystems, err := loadMatrixFile(p, arm, block, observed)
		if err != nil {
			return nil, nil, nil, err
		}

		rows = append(rows, fileRows...)
		systems = append(systems, fileSystems...)
	}

	return rows, systems, observed, nil
}

func readRunMetadata(path string, observed *facts) (resultArm, resultBlock string, resultErr error) {
	data, e := os.ReadFile(path)
	if e != nil {
		return "", "", e
	}

	var meta map[string]any
	if e := json.Unmarshal(data, &meta); e != nil {
		return "", "", e
	}

	if profile := str(meta, "profile"); profile != "" {
		observed.profiles[profile] = true
	}

	arm := str(meta, fieldArm)
	if arm == "" {
		arm = filepath.Base(filepath.Dir(path))
	}

	block := str(meta, blockLabel)
	if block == "" {
		block = strings.TrimPrefix(filepath.Base(filepath.Dir(filepath.Dir(path))), "block-")
	}

	return arm, block, nil
}

func loadMatrixFile(
	path, arm, block string,
	observed *facts,
) ([]analysis.DeltaRow, []map[string]any, error) {
	f, e := os.Open(filepath.Join(filepath.Dir(path), "matrix.jsonl"))
	if e != nil {
		return nil, nil, e
	}

	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 4096), 1<<20)

	var (
		rows    []analysis.DeltaRow
		systems []map[string]any
	)

	for scan.Scan() {
		if len(bytes.TrimSpace(scan.Bytes())) == 0 {
			continue
		}

		row, err := parseMatrixRow(scan.Bytes())
		if err != nil {
			_ = f.Close()
			return nil, nil, err
		}

		applyMatrixDefaults(row, arm, block)

		if isSystemRow(row) {
			systems = append(systems, row)
			continue
		}

		r, err := convertDeltaRow(row, observed)
		if err != nil {
			_ = f.Close()
			return nil, nil, err
		}

		rows = append(rows, r)
	}

	if e = scan.Err(); e != nil {
		_ = f.Close()
		return nil, nil, e
	}

	if e := f.Close(); e != nil {
		return nil, nil, e
	}

	return rows, systems, nil
}

func parseMatrixRow(data []byte) (map[string]any, error) {
	var row map[string]any
	if err := json.Unmarshal(data, &row); err != nil {
		return nil, err
	}

	return row, nil
}

func applyMatrixDefaults(row map[string]any, arm, block string) {
	if str(row, fieldArm) == "" {
		row[fieldArm] = arm
	}

	if str(row, blockLabel) == "" {
		row[blockLabel] = block
	}
}

func isSystemRow(row map[string]any) bool {
	return str(row, "kind") == "system" || str(row, fieldGroup) == "system"
}

func convertDeltaRow(row map[string]any, observed *facts) (analysis.DeltaRow, error) {
	rowArm, node, kernel := str(row, fieldArm), str(row, "node"), str(row, "kernel")
	if observed.nodes[rowArm] == nil {
		observed.nodes[rowArm] = map[string]bool{}
	}

	observed.nodes[rowArm][node] = true
	observed.kernels[kernel] = true

	rep, ok := row["rep"].(float64)
	if !ok || rep < 1 || rep != math.Trunc(rep) {
		return analysis.DeltaRow{}, errors.New("invalid repetition")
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

	return r, nil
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

	id, e := loadCampaignID(dir)
	if e != nil {
		return e
	}

	specs, e := deltaSpecs()
	if e != nil {
		return e
	}

	names, blocks, scenariosList := collectBlocks(rows)
	if len(names) == 0 {
		return errors.New("no block identifiers")
	}

	s := buildSummary(id, names, observed, systems)

	results, e := analyzeSpecs(specs, scenariosList, rows, names, observed, seed, resamples)
	if e != nil {
		return e
	}

	s.Results = results

	return writeDeltaOutputs(out, &s, systems, blocks)
}

func loadCampaignID(dir string) (string, error) {
	campaign := map[string]any{}
	if raw, e := os.ReadFile(filepath.Join(dir, "campaign.json")); e == nil {
		if e := json.Unmarshal(raw, &campaign); e != nil {
			return "", e
		}
	}

	id := str(campaign, "run_id")
	if id == "" {
		id = filepath.Base(dir)
	}

	return id, nil
}

func deltaSpecs() ([]spec, error) {
	catalog, e := scenarios.DeltaMetrics()
	if e != nil {
		return nil, e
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

	return specs, nil
}

func collectBlocks(
	rows []analysis.DeltaRow,
) (sortedNames []string, blockSet, scenarioSet map[string]bool) {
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

	return names, blocks, scenariosList
}

func buildSummary(id string, names []string, observed *facts, systems []map[string]any) summary {
	return summary{
		RunID:            id,
		Blocks:           names,
		Results:          []result{},
		Warnings:         buildWarnings(names, observed, systems),
		Metadata:         metadataFor(observed),
		Scope:            "historical-unverified",
		CampaignEligible: false,
	}
}

func buildWarnings(names []string, observed *facts, systems []map[string]any) []string {
	warnings := []string{}
	if len(names) < 3 {
		warnings = append(warnings, "Pilot only: fewer than three blocks; no confirmatory verdict.")
	}

	if observed.profiles["pilot"] {
		warnings = append(warnings, "Pilot profile: no verdict is claimed.")
	}

	if crossNodeMismatch(observed) {
		warnings = append(warnings, "Cross-node campaign: kernel is confounded with VM identity and host placement.")
	}

	if stealTransitionMissing(systems) {
		warnings = append(
			warnings,
			"The steal scenario did not observe a preferred-mask transition; the governor was not exercised.",
		)
	}

	return warnings
}

func crossNodeMismatch(observed *facts) bool {
	a, b := observed.nodes[stockLabel], observed.nodes[modeCustom]
	if len(a) == 0 || len(b) == 0 {
		return false
	}

	equal := len(a) == len(b)
	for node := range a {
		if !b[node] {
			equal = false
		}
	}

	return !equal
}

func stealTransitionMissing(systems []map[string]any) bool {
	stealSeen, changed := false, false

	for _, row := range systems {
		if str(row, scenarioLabel) == "steal" {
			stealSeen = true

			if n, ok := row["preferred_changes"].(float64); ok && n > 0 {
				changed = true
			}
		}
	}

	return stealSeen && !changed
}

func metadataFor(observed *facts) map[string]string {
	nodes := map[string]bool{}
	for _, values := range observed.nodes {
		for node := range values {
			nodes[node] = true
		}
	}

	kernels := make([]string, 0, len(observed.kernels))
	for kernel := range observed.kernels {
		kernels = append(kernels, kernel)
	}

	sort.Strings(kernels)

	nodeNames := make([]string, 0, len(nodes))
	for node := range nodes {
		nodeNames = append(nodeNames, node)
	}

	sort.Strings(nodeNames)

	return map[string]string{
		"nodes":   strings.Join(nodeNames, ", "),
		"kernels": strings.Join(kernels, ", "),
	}
}

func normalizeSpec(sp *spec) {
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
}

func contrastArms(sp *spec) (control, treatment string) {
	if sp.Contrast == "governor" {
		return "custom-nogov", modeCustomGov
	}

	return stockLabel, modeCustom
}

func selectContrastRows(
	rows []analysis.DeltaRow,
	sp *spec,
	control, treatment string,
) (selected []analysis.DeltaRow, presentBlocks map[string]bool) {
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

	return subset, present
}

func ensurePresentBlocks(
	subset []analysis.DeltaRow,
	present map[string]bool,
	names []string,
	sp *spec,
	control string,
) []analysis.DeltaRow {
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

	return subset
}

func analyzeSpec(
	sp *spec,
	rows []analysis.DeltaRow,
	names []string,
	observed *facts,
	seed uint32,
	resamples int,
) (result, error) {
	normalizeSpec(sp)
	control, treatment := contrastArms(sp)
	subset, present := selectContrastRows(rows, sp, control, treatment)
	subset = ensurePresentBlocks(subset, present, names, sp, control)

	r, e := analysis.AnalyzeDeltaWithResamples(subset, sp.DeltaSpec, seed, resamples)
	if e != nil {
		return result{}, e
	}

	if observed.profiles["pilot"] && sp.Expected != "descriptive" {
		r.Decision = "inconclusive"
		r.Status = "INCONCLUSIVE"
	}

	return result{
		Scenario:        sp.Scenario,
		Group:           sp.Group,
		Metric:          sp.Metric,
		Feature:         sp.Feature,
		Expected:        sp.Expected,
		Direction:       sp.Direction,
		Control:         r.Control,
		Treatment:       r.Treatment,
		Blocks:          len(r.Pairs),
		ControlMedian:   r.ControlMedian,
		TreatmentMedian: r.TreatmentMedian,
		Ratio:           r.Ratio,
		OrientedRatio:   r.OrientedRatio,
		CILow:           r.CILow,
		CIHigh:          r.CIHigh,
		Decision:        r.Decision,
		Status:          r.Status,
		Rationale:       sp.Rationale,
		PerBlock:        r.Pairs,
	}, nil
}

func analyzeSpecs(
	specs []spec,
	scenariosList map[string]bool,
	rows []analysis.DeltaRow,
	names []string,
	observed *facts,
	seed uint32,
	resamples int,
) ([]result, error) {
	results := []result{}

	for i := range specs {
		sp := &specs[i]
		if !scenariosList[sp.Scenario] {
			continue
		}

		res, e := analyzeSpec(sp, rows, names, observed, seed, resamples)
		if e != nil {
			return nil, e
		}

		results = append(results, res)
	}

	return results, nil
}

func writeDeltaOutputs(out string, s *summary, systems []map[string]any, blocks map[string]bool) error {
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

	if e := writeDeltaSummaryCSV(out, s.Results); e != nil {
		return e
	}

	return writeDeltaSummaryMarkdown(out, s, systems, blocks)
}

func writeDeltaSummaryCSV(out string, results []result) error {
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

	for i := range results {
		r := &results[i]

		if e != nil {
			break
		}

		e = w.Write(deltaCSVRow(r))
	}

	w.Flush()

	if e == nil {
		e = w.Error()
	}

	if ce := f.Close(); e == nil {
		e = ce
	}

	return e
}

func deltaCSVRow(r *result) []string {
	return []string{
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
	}
}

func writeDeltaSummaryMarkdown(out string, s *summary, systems []map[string]any, blocks map[string]bool) error {
	var md strings.Builder
	fmt.Fprintf(
		&md,
		"# Scheduler delta\n\n- Run: `%s`\n- Blocks: %s\n- Historical input: provenance unverified; not campaign eligible.\n",
		s.RunID,
		strings.Join(s.Blocks, ", "),
	)

	for _, warning := range s.Warnings {
		fmt.Fprintf(&md, "- %s\n", warning)
	}

	fmt.Fprintln(
		&md,
		"\n| scenario | group | metric | control | treatment | ratio | decision | status |\n|---|---|---|---:|---:|---:|---|---|",
	)

	for i := range s.Results {
		writeDeltaMarkdownRow(&md, &s.Results[i])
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

func writeDeltaMarkdownRow(md *strings.Builder, r *result) {
	fmt.Fprintf(
		md,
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
