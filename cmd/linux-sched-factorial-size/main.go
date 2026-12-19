// linux-sched-factorial-size sizes a factorial pilot from recorded CSV rows.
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
		Scheduler     string          `json:"scheduler"`
		Policy        json.RawMessage `json:"policy,omitempty"`
		Kind          string          `json:"contrast"`
		Paired        int             `json:"paired_blocks"`
		Effect        float64         `json:"effect"`
		SD            float64         `json:"sd_log_ratio"`
		Required      int             `json:"required_n"`
		Upper         float64         `json:"sd_upper95_log_ratio"`
		RequiredUpper int             `json:"required_n_upper95"`
	}
)

type scenario struct {
	Scenario    string     `json:"scenario"`
	Metric      string     `json:"metric"`
	Descriptive bool       `json:"descriptive"`
	Contrasts   []contrast `json:"contrasts"`
	Raw         int        `json:"required_n_raw"`
	Floored     int        `json:"required_n_floored"`
	Count       int        `json:"confirmatory_blocks"`
	Upper       int        `json:"confirmatory_blocks_upper95"`
	Balance     int        `json:"balanced_multiple"`
}

func lower(metric, direction string) bool {
	if direction != "" {
		return direction == "lower-is-better"
	}

	switch metric {
	case "latency_p99_ms",
		"latency_p50_ms",
		"submit_to_scheduled_p99_ms",
		"runqlat_p99_us",
		"runqlen_p99",
		"throttled_period_ratio",
		"throttled_usec",
		"throttled_time_ms",
		"throttled_time_us":
		return true
	}

	return false
}

func build(data []byte) (map[string]any, error) {
	groups, err := parseFactorialPilot(data)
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
		s, err := buildFactorialScenario(k, groups[k])
		if err != nil {
			return nil, err
		}

		list = append(list, s)
	}

	return map[string]any{
		"schema_version":             1,
		"control_scheduler":          "eevdf",
		"performance_effect":         .05,
		"throttle_effect":            .1,
		"practical_effect_by_metric": map[string]float64{},
		"power":                      .9,
		"alpha":                      .05,
		"primary_contrasts":          55,
		"alpha_per_contrast":         .05 / 55,
		"min_blocks":                 12,
		"balance_multiple":           12,
		"policies":                   []string{unlimitedLabel, modeLimited},
		"scenarios":                  list,
	}, nil
}

func parseFactorialPilot(data []byte) (map[key]map[string]map[string]map[string]float64, error) {
	r := csv.NewReader(bytes.NewReader(data))

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	idx, err := parseFactorialColumns(header)
	if err != nil {
		return nil, err
	}

	groups := map[key]map[string]map[string]map[string]float64{}

	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, err
		}

		parsed, err := parseFactorialRow(idx, row)
		if err != nil {
			return nil, err
		}

		if err := addFactorialObservation(groups, parsed.k, parsed.arm, parsed.policy, parsed.block, parsed.value); err != nil {
			return nil, err
		}
	}

	return groups, nil
}

func parseFactorialColumns(header []string) (map[string]int, error) {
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

type parsedFactorialRow struct {
	k                  key
	arm, policy, block string
	value              float64
}

func parseFactorialRow(idx map[string]int, row []string) (parsed parsedFactorialRow, resultErr error) {
	get := func(k string) string {
		if i, ok := idx[k]; ok {
			return strings.TrimSpace(row[i])
		}

		return ""
	}
	k := key{get("workload"), get("metric"), get("direction")}
	arm, policy, block := get("scheduler"), get("policy"), get("block_id")

	v, err := strconv.ParseFloat(get("value"), 64)
	if err != nil || !validFactorialObservation(k, arm, policy, block, v) {
		return parsedFactorialRow{}, fmt.Errorf("invalid observation")
	}

	return parsedFactorialRow{k: k, arm: arm, policy: policy, block: block, value: v}, nil
}

func validFactorialObservation(k key, arm, policy, block string, v float64) bool {
	if !validFactorialValue(v) || k.workload == "" || k.metric == "" || arm == "" || block == "" {
		return false
	}

	return validFactorialPolicy(policy) && validFactorialDirection(k.direction)
}

func validFactorialValue(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validFactorialPolicy(policy string) bool {
	return policy == "" || policy == modeLimited || policy == unlimitedLabel
}

func validFactorialDirection(direction string) bool {
	return direction == "" || direction == "higher-is-better" || direction == "lower-is-better"
}

func addFactorialObservation(
	groups map[key]map[string]map[string]map[string]float64,
	k key,
	arm, policy, block string,
	v float64,
) error {
	if groups[k] == nil {
		groups[k] = map[string]map[string]map[string]float64{}
	}

	if groups[k][arm] == nil {
		groups[k][arm] = map[string]map[string]float64{}
	}

	if groups[k][arm][policy] == nil {
		groups[k][arm][policy] = map[string]float64{}
	}

	if _, ok := groups[k][arm][policy][block]; ok {
		return fmt.Errorf("duplicate observation")
	}

	groups[k][arm][policy][block] = v

	return nil
}

type scenarioBuilder struct {
	k        key
	g        map[string]map[string]map[string]float64
	control  map[string]map[string]float64
	throttle bool
	s        scenario
	maxUpper int
}

func buildFactorialScenario(k key, g map[string]map[string]map[string]float64) (scenario, error) {
	control := g["eevdf"]
	if len(control) == 0 {
		return scenario{}, fmt.Errorf("no control arm for %s", k.workload)
	}

	arms, policies := factorialArmsAndPolicies(g)
	throttle := strings.Contains(strings.ToLower(k.metric), "throttl")

	b := scenarioBuilder{
		k:        k,
		g:        g,
		control:  control,
		throttle: throttle,
		s:        scenario{Scenario: k.workload, Metric: k.metric, Balance: 12, Contrasts: []contrast{}},
	}
	for _, arm := range arms {
		if err := addFactorialArmContrasts(&b, arm, policies); err != nil {
			return scenario{}, err
		}
	}

	if len(b.s.Contrasts) == 0 {
		return scenario{}, fmt.Errorf("no paired contrasts")
	}

	b.s.Floored = max(b.s.Raw, 12)
	b.s.Count = ((b.s.Floored + 11) / 12) * 12
	b.s.Upper = ((max(b.maxUpper, 12) + 11) / 12) * 12

	return b.s, nil
}

func factorialArmsAndPolicies(
	g map[string]map[string]map[string]float64,
) (resultArms []string, resultPolicies map[string]bool) {
	arms := []string{}
	policies := map[string]bool{}

	for a, p := range g {
		if a != "eevdf" {
			arms = append(arms, a)
		}

		for name := range p {
			policies[name] = true
		}
	}

	sort.Strings(arms)

	return arms, policies
}

func addFactorialArmContrasts(b *scenarioBuilder, arm string, policies map[string]bool) error {
	switch {
	case b.throttle:
		return b.add(arm, throttlePolicy(policies), "throttling", false)
	case interactionPoliciesAvailable(policies, b.control):
		if b.g[arm][modeLimited] != nil && b.g[arm][unlimitedLabel] != nil {
			return b.add(arm, modeLimited, "performance_interaction", true)
		}

		return nil
	default:
		for _, policy := range orderedPolicies(b.g[arm]) {
			if err := b.add(arm, policy, "performance", false); err != nil {
				return err
			}
		}

		return nil
	}
}

func throttlePolicy(policies map[string]bool) string {
	policy := modeLimited
	if !policies[policy] {
		policy = ""
		if policies[unlimitedLabel] {
			policy = unlimitedLabel
		}
	}

	return policy
}

func interactionPoliciesAvailable(policies map[string]bool, control map[string]map[string]float64) bool {
	return policies[modeLimited] && policies[unlimitedLabel] &&
		control[modeLimited] != nil && control[unlimitedLabel] != nil
}

func orderedPolicies(arm map[string]map[string]float64) []string {
	policies := make([]string, 0, len(arm))
	for policy := range arm {
		policies = append(policies, policy)
	}

	sort.Slice(policies, func(i, j int) bool {
		if policies[i] == "" {
			return false
		}

		if policies[j] == "" {
			return true
		}

		return policies[i] < policies[j]
	})

	return policies
}

func (b *scenarioBuilder) add(arm, policy, kind string, interaction bool) error {
	ids := pairedPolicyBlocks(b.g, b.control, arm, policy, interaction)
	if len(ids) < 3 {
		return fmt.Errorf("%s: fewer than three paired blocks", arm)
	}

	logs := policyComparisonLogs(b.k, b.g, b.control, arm, policy, interaction, ids)

	entry, n, u, err := buildPolicyContrast(arm, policy, kind, interaction, ids, logs, b.throttle)
	if err != nil {
		return err
	}

	b.s.Contrasts = append(b.s.Contrasts, entry)
	if n > b.s.Raw {
		b.s.Raw = n
	}

	if u > b.maxUpper {
		b.maxUpper = u
	}

	return nil
}

func pairedPolicyBlocks(
	g map[string]map[string]map[string]float64,
	control map[string]map[string]float64,
	arm, policy string,
	interaction bool,
) []string {
	p, c := g[arm][policy], control[policy]
	if interaction {
		p = g[arm][modeLimited]
		c = control[modeLimited]
	}

	ids := []string{}

	for id := range p {
		if _, ok := c[id]; !ok {
			continue
		}

		if interaction && !hasInteractionBlock(g, control, arm, id) {
			continue
		}

		ids = append(ids, id)
	}

	sort.Strings(ids)

	return ids
}

func hasInteractionBlock(
	g map[string]map[string]map[string]float64,
	control map[string]map[string]float64,
	arm, id string,
) bool {
	if _, ok := g[arm][unlimitedLabel][id]; !ok {
		return false
	}

	_, ok := control[unlimitedLabel][id]

	return ok
}

func policyComparisonLogs(
	k key,
	g map[string]map[string]map[string]float64,
	control map[string]map[string]float64,
	arm, policy string,
	interaction bool,
	ids []string,
) []float64 {
	p, c := g[arm][policy], control[policy]
	if interaction {
		p = g[arm][modeLimited]
		c = control[modeLimited]
	}

	logs := make([]float64, 0, len(ids))
	for _, id := range ids {
		x := math.Log(p[id]) - math.Log(c[id])
		if interaction {
			x -= math.Log(g[arm][unlimitedLabel][id]) - math.Log(control[unlimitedLabel][id])
		}

		if lower(k.metric, k.direction) {
			x = -x
		}

		logs = append(logs, x)
	}

	return logs
}

func buildPolicyContrast(
	arm, policy, kind string,
	interaction bool,
	ids []string,
	logs []float64,
	throttle bool,
) (entry contrast, requiredCount, upperCount int, resultErr error) {
	sd, upper, err := sizing.Spread(logs)
	if err != nil {
		return contrast{}, 0, 0, err
	}

	effect := .05
	if throttle {
		effect = .1
	}

	n, err := sizing.Required(sd, effect, .05/55, .9)
	if err != nil {
		return contrast{}, 0, 0, err
	}

	u, err := sizing.Required(upper, effect, .05/55, .9)
	if err != nil {
		return contrast{}, 0, 0, err
	}

	entry = contrast{
		Scheduler:     arm,
		Kind:          kind,
		Paired:        len(ids),
		Effect:        effect,
		SD:            math.RoundToEven(sd*1e6) / 1e6,
		Required:      n,
		Upper:         math.RoundToEven(upper*1e6) / 1e6,
		RequiredUpper: u,
	}
	if !interaction {
		entry.Policy = json.RawMessage("null")
		if policy != "" {
			entry.Policy, _ = json.Marshal(policy)
		}
	}

	return entry, n, u, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-factorial-size", flag.ContinueOnError)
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
