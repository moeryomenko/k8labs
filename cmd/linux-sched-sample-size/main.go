// linux-sched-sample-size estimates balanced confirmatory counts from pilot CSV.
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
	"github.com/moeryomenko/k8labs/internal/experiment/sizing"
)

type (
	key      struct{ workload, metric, direction string }
	contrast struct {
		Scheduler     string  `json:"scheduler"`
		Paired        int     `json:"paired_blocks"`
		Effect        float64 `json:"effect"`
		SD            float64 `json:"sd_log_ratio"`
		Required      int     `json:"required_n"`
		Upper         float64 `json:"sd_upper95_log_ratio"`
		RequiredUpper int     `json:"required_n_upper95"`
	}
)

type scenario struct {
	Scenario    string     `json:"scenario"`
	Metric      string     `json:"metric"`
	Descriptive bool       `json:"descriptive"`
	Contrasts   []contrast `json:"contrasts"`
	Raw         int        `json:"required_n_raw"`
	Floored     int        `json:"required_n_floored"`
	Count       *int       `json:"confirmatory_blocks"`
	Upper       *int       `json:"confirmatory_blocks_upper95"`
	Balance     int        `json:"balanced_multiple"`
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

func build(data []byte) (map[string]any, error) {
	groups, err := parseSamplePilot(data)
	if err != nil {
		return nil, err
	}

	if len(groups) == 0 {
		return nil, fmt.Errorf("empty pilot")
	}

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

	list := []scenario{}

	for _, k := range keys {
		s, err := buildSampleScenario(k, groups[k])
		if err != nil {
			return nil, err
		}

		list = append(list, s)
	}

	return map[string]any{
		"schema_version":             1,
		"control_scheduler":          "eevdf",
		"practical_effect_by_metric": map[string]float64{fieldLatencyP99Ms: .2},
		"power":                      .8,
		"alpha":                      .05,
		"primary_contrasts":          10,
		"alpha_per_contrast":         .005,
		"min_blocks":                 5,
		"balance_multiple":           3,
		"scenarios":                  list,
	}, nil
}

func parseSamplePilot(data []byte) (map[key]map[string]map[string]float64, error) {
	r := csv.NewReader(bytes.NewReader(data))

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	idx, err := parseSampleColumns(header)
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

		k, arm, block, v, err := parseSampleRow(idx, row)
		if err != nil {
			return nil, err
		}

		if err := addSampleObservation(groups, k, arm, block, v); err != nil {
			return nil, err
		}
	}

	return groups, nil
}

func parseSampleColumns(header []string) (map[string]int, error) {
	idx := map[string]int{}
	for i, k := range header {
		if _, ok := idx[k]; ok {
			return nil, fmt.Errorf("duplicate column %s", k)
		}

		idx[k] = i
	}

	for _, k := range []string{"block_id", "workload", "metric", "scheduler", "value"} {
		if _, ok := idx[k]; !ok {
			return nil, fmt.Errorf("missing column %s", k)
		}
	}

	return idx, nil
}

func parseSampleRow(
	idx map[string]int,
	row []string,
) (observationKey key, observationArm, observationBlock string, observationValue float64, resultErr error) {
	get := func(k string) string {
		if i, ok := idx[k]; ok {
			return strings.TrimSpace(row[i])
		}

		return ""
	}
	k := key{get("workload"), get("metric"), get("direction")}
	arm, block := get("scheduler"), get("block_id")

	v, err := strconv.ParseFloat(get("value"), 64)
	if err != nil || !validSampleObservation(k, arm, block, v) {
		return key{}, "", "", 0, fmt.Errorf("invalid observation")
	}

	return k, arm, block, v, nil
}

func validSampleObservation(k key, arm, block string, v float64) bool {
	if !validSampleValue(v) || k.workload == "" || k.metric == "" || arm == "" || block == "" {
		return false
	}

	return validSampleDirection(k.direction)
}

func validSampleValue(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validSampleDirection(direction string) bool {
	return direction == "" || direction == "higher-is-better" || direction == "lower-is-better"
}

func addSampleObservation(
	groups map[key]map[string]map[string]float64,
	k key,
	arm, block string,
	v float64,
) error {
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

func buildSampleScenario(k key, g map[string]map[string]float64) (scenario, error) {
	control := g["eevdf"]
	if len(control) == 0 {
		return scenario{}, fmt.Errorf("no control arm for %s", k.workload)
	}

	arms := []string{}

	for a := range g {
		if a != "eevdf" {
			arms = append(arms, a)
		}
	}

	sort.Strings(arms)

	if len(arms) == 0 {
		return scenario{}, fmt.Errorf("no treatment arms")
	}

	s := scenario{
		Scenario:    k.workload,
		Metric:      k.metric,
		Descriptive: k.workload == "mixed-http-ffmpeg",
		Balance:     3,
		Contrasts:   []contrast{},
	}
	maxUpper := 0

	for _, arm := range arms {
		n, u, err := estimateArmSampleSize(k, g, control, &s, arm)
		if err != nil {
			return scenario{}, err
		}

		if n > s.Raw {
			s.Raw = n
		}

		if u > maxUpper {
			maxUpper = u
		}
	}

	s.Floored = max(s.Raw, 5)
	if !s.Descriptive {
		n := ((s.Floored + 2) / 3) * 3
		u := ((maxUpper + 2) / 3) * 3
		s.Count = &n
		s.Upper = &u
	}

	return s, nil
}

func estimateArmSampleSize(
	k key,
	g map[string]map[string]float64,
	control map[string]float64,
	s *scenario,
	arm string,
) (required, upperRequired int, resultErr error) {
	ids := []string{}

	for b := range g[arm] {
		if _, ok := control[b]; ok {
			ids = append(ids, b)
		}
	}

	sort.Strings(ids)

	if len(ids) < 3 {
		return 0, 0, fmt.Errorf("%s: fewer than three paired blocks", arm)
	}

	logs := make([]float64, 0, len(ids))
	for _, id := range ids {
		x := math.Log(g[arm][id] / control[id])
		if lower(k.metric, k.direction) {
			x = -x
		}

		logs = append(logs, x)
	}

	sd, upper, err := sizing.Spread(logs)
	if err != nil {
		return 0, 0, err
	}

	effect := .05
	if k.metric == fieldLatencyP99Ms {
		effect = .2
	}

	n, err := sizing.Required(sd, effect, .005, .8)
	if err != nil {
		return 0, 0, err
	}

	u, err := sizing.Required(upper, effect, .005, .8)
	if err != nil {
		return 0, 0, err
	}

	s.Contrasts = append(
		s.Contrasts,
		contrast{
			Scheduler:     arm,
			Paired:        len(ids),
			Effect:        effect,
			SD:            math.RoundToEven(sd*1e6) / 1e6,
			Required:      n,
			Upper:         math.RoundToEven(upper*1e6) / 1e6,
			RequiredUpper: u,
		},
	)

	return n, u, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-sample-size", flag.ContinueOnError)
	in := f.String("pilot-blocks", "", "")

	output := f.String("output", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *in == "" || *output == "" || f.NArg() != 0 {
		return fmt.Errorf("pilot-blocks and output required")
	}

	b, err := evidencefile.Read(*in, 16<<20)
	if err != nil {
		return err
	}

	record, err := build(b)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(*output), 0o755); err != nil {
		return err
	}

	if err := evidencefile.Publish(*output, data, *in); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %s\n", *output)

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
