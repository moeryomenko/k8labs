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
	r := csv.NewReader(bytes.NewReader(data))
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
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
	groups := map[key]map[string]map[string]map[string]float64{}
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		get := func(k string) string {
			if i, ok := idx[k]; ok {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		k := key{get("workload"), get("metric"), get("direction")}
		arm, policy, block := get("scheduler"), get("policy"), get("block_id")
		v, err := strconv.ParseFloat(get("value"), 64)
		if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) || k.workload == "" || k.metric == "" || arm == "" ||
			block == "" ||
			(policy != "" && policy != modeLimited && policy != unlimitedLabel) ||
			(k.direction != "" && k.direction != "higher-is-better" && k.direction != "lower-is-better") {
			return nil, fmt.Errorf("invalid observation")
		}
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
			return nil, fmt.Errorf("duplicate observation")
		}
		groups[k][arm][policy][block] = v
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
		g := groups[k]
		control := g["eevdf"]
		if len(control) == 0 {
			return nil, fmt.Errorf("no control arm for %s", k.workload)
		}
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
		throttle := strings.Contains(strings.ToLower(k.metric), "throttl")
		s := scenario{Scenario: k.workload, Metric: k.metric, Balance: 12, Contrasts: []contrast{}}
		maxUpper := 0
		add := func(arm, policy, kind string, interaction bool) error {
			p := g[arm][policy]
			c := control[policy]
			if interaction {
				p = g[arm][modeLimited]
				c = control[modeLimited]
			}
			ids := []string{}
			for id := range p {
				if _, ok := c[id]; !ok {
					continue
				}
				if interaction {
					if _, ok := g[arm][unlimitedLabel][id]; !ok {
						continue
					}
					if _, ok := control[unlimitedLabel][id]; !ok {
						continue
					}
				}
				ids = append(ids, id)
			}
			sort.Strings(ids)
			if len(ids) < 3 {
				return fmt.Errorf("%s: fewer than three paired blocks", arm)
			}
			logs := []float64{}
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
			sd, upper, err := sizing.Spread(logs)
			if err != nil {
				return err
			}
			effect := .05
			if throttle {
				effect = .1
			}
			n, err := sizing.Required(sd, effect, .05/55, .9)
			if err != nil {
				return err
			}
			u, err := sizing.Required(upper, effect, .05/55, .9)
			if err != nil {
				return err
			}
			entry := contrast{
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
			s.Contrasts = append(s.Contrasts, entry)
			if n > s.Raw {
				s.Raw = n
			}
			if u > maxUpper {
				maxUpper = u
			}
			return nil
		}
		for _, arm := range arms {
			switch {
			case throttle:
				policy := modeLimited
				if !policies[policy] {
					policy = ""
					if policies[unlimitedLabel] {
						policy = unlimitedLabel
					}
				}
				if err := add(arm, policy, "throttling", false); err != nil {
					return nil, err
				}
			case policies[modeLimited] && policies[unlimitedLabel] && control[modeLimited] != nil && control[unlimitedLabel] != nil:
				if g[arm][modeLimited] != nil && g[arm][unlimitedLabel] != nil {
					if err := add(arm, modeLimited, "performance_interaction", true); err != nil {
						return nil, err
					}
				}
			default:
				p := []string{}
				for policy := range g[arm] {
					p = append(p, policy)
				}
				sort.Slice(p, func(i, j int) bool {
					if p[i] == "" {
						return false
					}
					if p[j] == "" {
						return true
					}
					return p[i] < p[j]
				})
				for _, policy := range p {
					if err := add(arm, policy, "performance", false); err != nil {
						return nil, err
					}
				}
			}
		}
		if len(s.Contrasts) == 0 {
			return nil, fmt.Errorf("no paired contrasts")
		}
		s.Floored = max(s.Raw, 12)
		s.Count = ((s.Floored + 11) / 12) * 12
		s.Upper = ((max(maxUpper, 12) + 11) / 12) * 12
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
