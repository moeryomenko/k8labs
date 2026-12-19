// linux-sched-analysis reduces recorded paired study rows. Outputs are
// historical calculations; provenance and live eligibility are not established.
package main

import (
	"bytes"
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

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
	"github.com/moeryomenko/k8labs/internal/experiment/sizing"
)

type (
	key     struct{ workload, metric, direction string }
	verdict struct {
		Workload    string   `json:"workload"`
		Metric      string   `json:"metric"`
		Scheduler   string   `json:"scheduler"`
		Blocks      int      `json:"blocks"`
		Ratio       float64  `json:"geometric_mean_ratio"`
		Low         *float64 `json:"ci_low"`
		High        *float64 `json:"ci_high"`
		BootLow     *float64 `json:"bootstrap_low"`
		BootHigh    *float64 `json:"bootstrap_high"`
		Decision    string   `json:"decision"`
		Effect      float64  `json:"effect"`
		Descriptive bool     `json:"descriptive"`
	}
)

type comparison struct {
	v        verdict
	mean, se float64
	df       int
	scores   [3]float64
}

func lower(metric, direction string) bool {
	if direction != "" {
		return direction == "lower-is-better"
	}

	switch metric {
	case fieldLatencyP99Ms, "latency_p50_ms", "submit_to_scheduled_p99_ms", "runqlat_p99_us", "runqlen_p99":
		return true
	}

	return false
}

func score(x, se float64) float64 {
	if se > 0 {
		return x / se
	}

	if x > 0 {
		return math.Inf(1)
	}

	if x < 0 {
		return math.Inf(-1)
	}

	return 0
}
func round(v float64) float64 { return math.RoundToEven(v*1e6) / 1e6 }
func parse(data []byte) (map[key]map[string]map[string]float64, error) {
	r := csv.NewReader(bytes.NewReader(data))

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	idx, err := parseColumns(header)
	if err != nil {
		return nil, err
	}

	groups := map[key]map[string]map[string]float64{}

	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, err
		}

		k, arm, block, v, err := parseObservation(idx, row)
		if err != nil {
			return nil, err
		}

		if err := addObservation(groups, k, arm, block, v); err != nil {
			return nil, err
		}
	}

	return groups, nil
}

func parseColumns(header []string) (map[string]int, error) {
	idx := map[string]int{}
	for i, k := range header {
		if _, ok := idx[k]; ok {
			return nil, fmt.Errorf("duplicate column %s", k)
		}

		idx[k] = i
	}

	for _, k := range []string{"block_id", workloadLabel, fieldMetric, schedulerLabel, "value"} {
		if _, ok := idx[k]; !ok {
			return nil, fmt.Errorf("missing column %s", k)
		}
	}

	return idx, nil
}

func parseObservation(
	idx map[string]int,
	row []string,
) (observationKey key, observationArm, observationBlock string, observationValue float64, resultErr error) {
	k := key{
		trimmedField(idx, row, workloadLabel),
		trimmedField(idx, row, fieldMetric),
		trimmedField(idx, row, "direction"),
	}
	arm, block := trimmedField(idx, row, schedulerLabel), trimmedField(idx, row, "block_id")

	v, err := strconv.ParseFloat(trimmedField(idx, row, "value"), 64)
	if err != nil || !validObservationKey(k, arm, block) || !validPositive(v) {
		return key{}, "", "", 0, fmt.Errorf("invalid observation")
	}

	return k, arm, block, v, nil
}

func trimmedField(idx map[string]int, row []string, name string) string {
	if i, ok := idx[name]; ok {
		return strings.TrimSpace(row[i])
	}

	return ""
}

func validObservationKey(k key, arm, block string) bool {
	if k.workload == "" || k.metric == "" || arm == "" || block == "" {
		return false
	}

	return k.direction == "" || k.direction == "lower-is-better" || k.direction == "higher-is-better"
}

func validPositive(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func addObservation(groups map[key]map[string]map[string]float64, k key, arm, block string, v float64) error {
	if groups[k] == nil {
		groups[k] = map[string]map[string]float64{}
	}

	if groups[k][arm] == nil {
		groups[k][arm] = map[string]float64{}
	}

	if _, ok := groups[k][arm][block]; ok {
		return fmt.Errorf("duplicate observation")
	}

	groups[k][arm][block] = v

	return nil
}

func analyze(
	groups map[key]map[string]map[string]float64,
	required map[[2]string]int,
) ([]verdict, []map[string]any, error) {
	keys := sortedAnalysisKeys(groups)
	results := []verdict{}
	skipped := []map[string]any{}
	comparisons := []comparison{}

	for _, k := range keys {
		g := groups[k]

		control := g["eevdf"]
		if len(control) == 0 {
			skipped = append(
				skipped,
				map[string]any{workloadLabel: k.workload, fieldMetric: k.metric, "reason": "no control arm"},
			)

			continue
		}

		for _, arm := range treatmentArms(g) {
			v, c, skip, err := analyzeArm(k, g, control, arm, required)
			if err != nil {
				return nil, nil, err
			}

			if skip != nil {
				skipped = append(skipped, skip)
				continue
			}

			if c != nil {
				comparisons = append(comparisons, *c)
				continue
			}

			results = append(results, *v)
		}
	}

	if err := applyHolm(comparisons); err != nil {
		return nil, nil, err
	}

	for i := range comparisons {
		results = append(results, comparisons[i].v)
	}

	return results, skipped, nil
}

func sortedAnalysisKeys(groups map[key]map[string]map[string]float64) []key {
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].workload != keys[j].workload {
			return keys[i].workload < keys[j].workload
		}

		if keys[i].metric != keys[j].metric {
			return keys[i].metric < keys[j].metric
		}

		return keys[i].direction < keys[j].direction
	})

	return keys
}

func treatmentArms(g map[string]map[string]float64) []string {
	arms := []string{}

	for arm := range g {
		if arm != "eevdf" {
			arms = append(arms, arm)
		}
	}

	sort.Strings(arms)

	return arms
}

func analyzeArm(
	k key,
	g map[string]map[string]float64,
	control map[string]float64,
	arm string,
	required map[[2]string]int,
) (*verdict, *comparison, map[string]any, error) {
	ids := []string{}

	for id := range g[arm] {
		if _, ok := control[id]; ok {
			ids = append(ids, id)
		}
	}

	sort.Strings(ids)

	if len(ids) < 3 {
		return nil, nil, map[string]any{
			workloadLabel:   k.workload,
			fieldMetric:     k.metric,
			schedulerLabel:  arm,
			"reason":        "fewer than 3 paired blocks",
			"shared_blocks": len(ids),
		}, nil
	}

	logs := make([]float64, 0, len(ids))
	mean := 0.0

	for _, id := range ids {
		x := math.Log(g[arm][id]) - math.Log(control[id])
		if lower(k.metric, k.direction) {
			x = -x
		}

		logs = append(logs, x)
		mean += x
	}

	mean /= float64(len(logs))

	effect := .05
	if k.metric == fieldLatencyP99Ms {
		effect = .2
	}

	v := verdict{
		Workload:    k.workload,
		Metric:      k.metric,
		Scheduler:   arm,
		Blocks:      len(logs),
		Ratio:       round(math.Exp(mean)),
		Effect:      effect,
		Descriptive: k.workload == "mixed-http-ffmpeg",
		Decision:    "inconclusive",
	}
	if want := required[[2]string{k.workload, k.metric}]; want > len(logs) {
		v.Decision = "incomplete"
		return &v, nil, nil, nil
	}

	return completeVerdict(logs, mean, effect, v)
}

func completeVerdict(logs []float64, mean, effect float64, v verdict) (*verdict, *comparison, map[string]any, error) {
	sd, _, err := sizing.Spread(logs)
	if err != nil {
		return nil, nil, nil, err
	}

	se := sd / math.Sqrt(float64(len(logs)))

	half, err := sizing.StudentT(.975, len(logs)-1)
	if err != nil {
		return nil, nil, nil, err
	}

	lo, hi := round(math.Exp(mean-half*se)), round(math.Exp(mean+half*se))
	v.Low = &lo
	v.High = &hi
	rng := legacyrand.New(20261015)

	samples := make([]float64, 10000)
	for i := range samples {
		sum := 0.0
		for range len(logs) {
			sum += logs[rng.Below(len(logs))]
		}

		samples[i] = sum / float64(len(logs))
	}

	sort.Float64s(samples)
	bl, bh := round(math.Exp(samples[249])), round(math.Exp(samples[9749]))
	v.BootLow = &bl

	v.BootHigh = &bh
	if v.Descriptive {
		v.Decision = "descriptive"
	}

	c := comparison{
		v:      v,
		mean:   mean,
		se:     se,
		df:     len(logs) - 1,
		scores: [3]float64{score(mean, se), score(mean-math.Log(1-effect), se), score(mean-math.Log(1+effect), se)},
	}

	return &v, &c, nil, nil
}

func applyHolm(comparisons []comparison) error {
	indices := []int{}

	for i := range comparisons {
		if !comparisons[i].v.Descriptive {
			indices = append(indices, i)
		}
	}

	if len(indices) > 10 {
		return fmt.Errorf("more contrasts than predeclared family")
	}

	for _, equiv := range []bool{false, true} {
		if err := applyHolmPass(comparisons, indices, equiv); err != nil {
			return err
		}
	}

	return nil
}

func applyHolmPass(comparisons []comparison, indices []int, equiv bool) error {
	sort.SliceStable(indices, func(i, j int) bool {
		a, b := comparisons[indices[i]], comparisons[indices[j]]
		if equiv {
			return math.Min(a.scores[1], -a.scores[2]) > math.Min(b.scores[1], -b.scores[2])
		}

		return math.Abs(a.scores[0]) > math.Abs(b.scores[0])
	})

	for pos, index := range indices {
		c := &comparisons[index]
		x := holmStatistic(c, equiv)

		sided := 2.0
		if equiv {
			sided = 1
		}

		crit, err := sizing.StudentT(1-.05/(sided*float64(10-pos)), c.df)
		if err != nil {
			return err
		}

		if x < crit {
			break
		}

		applyHolmDecision(c, equiv)
	}

	return nil
}

func holmStatistic(c *comparison, equiv bool) float64 {
	if equiv {
		return math.Min(c.scores[1], -c.scores[2])
	}

	return math.Abs(c.scores[0])
}

func applyHolmDecision(c *comparison, equiv bool) {
	switch {
	case equiv:
		if c.v.Decision == "inconclusive" {
			c.v.Decision = "equivalent"
		}
	case c.mean >= math.Log(1+c.v.Effect):
		c.v.Decision = improvementLabel
	case c.mean <= -math.Log(1+c.v.Effect):
		c.v.Decision = "regression"
	}
}

func requiredCounts(data []byte) (map[[2]string]int, error) {
	return sizing.ParseCounts(data)
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-analysis", flag.ContinueOnError)
	blocks := f.String("blocks", "", "")
	output := f.String("output-dir", "", "")

	sample := f.String("sample-size", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *blocks == "" || *output == "" || f.NArg() != 0 {
		return fmt.Errorf("blocks and output-dir required")
	}

	return executeAnalysis(*blocks, *output, *sample, out)
}

func executeAnalysis(blocks, output, sample string, out io.Writer) error {
	groups, required, samplePath, err := loadAnalysisInputs(blocks, sample)
	if err != nil {
		return err
	}

	verdicts, skipped, err := analyze(groups, required)
	if err != nil {
		return err
	}

	if len(verdicts) == 0 {
		return fmt.Errorf("no comparable paired blocks")
	}

	summary := map[string]any{
		"schema_version":             2,
		"scope":                      "historical-unverified",
		"control_scheduler":          "eevdf",
		"practical_effect":           .05,
		"practical_effect_by_metric": map[string]float64{fieldLatencyP99Ms: .2},
		"descriptive_workloads":      []string{"mixed-http-ffmpeg"},
		"min_blocks_for_verdict":     3,
		"primary_contrasts":          10,
		"multiplicity":               "holm step-down over the predeclared family",
		"lower_is_better_fallback": []string{
			"latency_p50_ms",
			fieldLatencyP99Ms,
			"runqlat_p99_us",
			"runqlen_p99",
			"submit_to_scheduled_p99_ms",
		},
		"bootstrap_resamples": 10000,
		"bootstrap_seed":      20261015,
		"verdicts":            verdicts,
		"skipped":             skipped,
	}

	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}

	raw = append(raw, '\n')

	csvData, err := summaryCSV(verdicts)
	if err != nil {
		return err
	}

	if err := publishAnalysis(output, blocks, csvData, raw, samplePath); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d historical-unverified verdicts to %s\n", len(verdicts), output)

	return err
}

func loadAnalysisInputs(
	blocks, sample string,
) (resultGroups map[key]map[string]map[string]float64, resultRequired map[[2]string]int, resultSamplePath string, resultErr error) {
	data, err := evidencefile.Read(blocks, 16<<20)
	if err != nil {
		return nil, nil, "", err
	}

	groups, err := parse(data)
	if err != nil {
		return nil, nil, "", err
	}

	samplePath, err := resolveSamplePath(blocks, sample)
	if err != nil {
		return nil, nil, "", err
	}

	required, err := loadRequiredCounts(samplePath)
	if err != nil {
		return nil, nil, "", err
	}

	return groups, required, samplePath, nil
}

func resolveSamplePath(blocks, sample string) (string, error) {
	if sample != "" {
		return sample, nil
	}

	candidate := filepath.Join(filepath.Dir(filepath.Dir(blocks)), "sample-size.json")
	if _, e := os.Lstat(candidate); e == nil {
		return candidate, nil
	} else if !os.IsNotExist(e) {
		return "", e
	}

	return "", nil
}

func loadRequiredCounts(samplePath string) (map[[2]string]int, error) {
	if samplePath == "" {
		return requiredCounts(nil)
	}

	sampleData, err := evidencefile.Read(samplePath, 4<<20)
	if err != nil {
		return nil, err
	}

	return requiredCounts(sampleData)
}

func summaryCSV(verdicts []verdict) ([]byte, error) {
	var csvout bytes.Buffer

	w := csv.NewWriter(&csvout)
	_ = w.Write(
		[]string{
			"scope",
			workloadLabel,
			fieldMetric,
			schedulerLabel,
			"blocks",
			"geometric_mean_ratio",
			"ci_low",
			"ci_high",
			"bootstrap_low",
			"bootstrap_high",
			"decision",
			"effect",
			"descriptive",
		},
	)

	for i := range verdicts {
		v := &verdicts[i]
		_ = w.Write(
			[]string{
				"historical-unverified",
				v.Workload,
				v.Metric,
				v.Scheduler,
				strconv.Itoa(v.Blocks),
				fmt.Sprintf("%.6f", v.Ratio),
				numText(v.Low),
				numText(v.High),
				numText(v.BootLow),
				numText(v.BootHigh),
				v.Decision,
				fmt.Sprintf("%.2f", v.Effect),
				yesNoText(v.Descriptive),
			},
		)
	}

	w.Flush()

	if err := w.Error(); err != nil {
		return nil, err
	}

	return csvout.Bytes(), nil
}

func numText(v *float64) string {
	if v == nil {
		return "nan"
	}

	return fmt.Sprintf("%.6f", *v)
}

func yesNoText(v bool) string {
	if v {
		return "yes"
	}

	return "no"
}

func publishAnalysis(output, blocks string, csvData, raw []byte, samplePath string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}

	if err := rejectSampleOutput(output, samplePath); err != nil {
		return err
	}

	if err := evidencefile.Publish(filepath.Join(output, "summary.csv"), csvData, blocks); err != nil {
		return err
	}

	return evidencefile.Publish(filepath.Join(output, "summary.json"), raw, blocks)
}

func rejectSampleOutput(output, samplePath string) error {
	if samplePath == "" {
		return nil
	}

	source, e := os.Stat(samplePath)
	if e != nil {
		return e
	}

	for _, name := range []string{"summary.csv", "summary.json"} {
		target, e := os.Lstat(filepath.Join(output, name))
		if e == nil && os.SameFile(source, target) {
			return fmt.Errorf("output is the sample-size input")
		}

		if e != nil && !os.IsNotExist(e) {
			return e
		}
	}

	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
