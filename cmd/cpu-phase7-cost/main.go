// Command cpu-phase7-cost calculates a hypothetical exposure from Phase 4 data.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type evidence struct {
	ID     string `json:"experiment_id"`
	Config struct {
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
type scenario struct {
	ID                string   `json:"experiment_id"`
	Config            string   `json:"config"`
	ConfiguredLimit   string   `json:"configured_limit"`
	Periods           uint64   `json:"periods"`
	Throttled         uint64   `json:"throttled_periods"`
	Rate              float64  `json:"bogo_ops_per_second"`
	ThrottleRatio     float64  `json:"throttled_period_ratio"`
	PerformanceChange float64  `json:"performance_change_fraction"`
	Exposure          float64  `json:"illustrative_cost_index_per_month"`
	RevenueChange     *float64 `json:"illustrative_revenue_change_per_month,omitempty"`
}
type model struct {
	Reference          string     `json:"reference_run"`
	NodeCount          int        `json:"node_count"`
	HourlyNodeCost     float64    `json:"hourly_node_cost"`
	MonthlyClusterCost float64    `json:"monthly_cluster_cost"`
	BaselineRPS        *float64   `json:"baseline_rps,omitempty"`
	RevenuePerRequest  *float64   `json:"revenue_per_request,omitempty"`
	Note               string     `json:"interpretation"`
	Scenarios          []scenario `json:"scenarios"`
}

func calculate(dir, reference string, nodes int, hourly float64) (model, error) {
	var out model
	if reference == "" || nodes < 1 || math.IsNaN(hourly) || math.IsInf(hourly, 0) || hourly <= 0 {
		return out, errors.New("explicit reference, positive node count and hourly cost required")
	}
	monthly := float64(nodes) * hourly * 730
	if math.IsInf(monthly, 0) {
		return out, errors.New("cost overflow")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "cpu-bound-*-throttle-*.json"))
	if err != nil {
		return out, err
	}
	if len(paths) == 0 {
		return out, errors.New("no Phase 4 evidence")
	}
	seen := map[string]bool{}
	rates := map[string]float64{}
	rows := []scenario{}
	for _, path := range paths {
		raw, e := evidencefile.ReadJSON(path, 8<<20)
		if e != nil {
			return out, e
		}
		var r evidence
		if e = json.Unmarshal(raw, &r); e != nil {
			return out, fmt.Errorf("%s: %w", path, e)
		}
		if r.ID == "" || r.Config.Name == "" || r.Config.Limit == "" || r.Exit == nil || *r.Exit != 0 ||
			r.Performance == nil ||
			r.Performance.Rate == nil {
			return out, fmt.Errorf("%s: incomplete run", path)
		}
		if seen[r.ID] {
			return out, errors.New("duplicate run identity")
		}
		seen[r.ID] = true
		rate := *r.Performance.Rate
		if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
			return out, errors.New("invalid throughput")
		}
		d := map[string]uint64{}
		for _, key := range []string{"nr_periods", "nr_throttled"} {
			a, aok := r.Before[key]
			b, bok := r.After[key]
			if !aok || !bok || b < a {
				return out, fmt.Errorf("%s: missing or reset %s", r.ID, key)
			}
			d[key] = b - a
		}
		if d["nr_periods"] == 0 || d["nr_throttled"] > d["nr_periods"] {
			return out, errors.New("invalid period counts")
		}
		ratio := float64(d["nr_throttled"]) / float64(d["nr_periods"])
		rows = append(
			rows,
			scenario{
				ID:              r.ID,
				Config:          r.Config.Name,
				ConfiguredLimit: r.Config.Limit,
				Periods:         d["nr_periods"],
				Throttled:       d["nr_throttled"],
				Rate:            rate,
				ThrottleRatio:   ratio,
				Exposure:        monthly * ratio,
			},
		)
		rates[r.ID] = rate
	}
	base, ok := rates[reference]
	if !ok {
		return out, errors.New("reference run not present")
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	for i := range rows {
		rows[i].PerformanceChange = (rows[i].Rate - base) / base
		if math.IsInf(rows[i].PerformanceChange, 0) || math.IsNaN(rows[i].PerformanceChange) {
			return out, errors.New("performance comparison overflow")
		}
	}
	return model{
		Reference:          reference,
		NodeCount:          nodes,
		HourlyNodeCost:     hourly,
		MonthlyClusterCost: monthly,
		Note:               "The illustrative index multiplies throttled-period fraction by supplied cluster cost; it is not measured waste, a bound on waste, or savings. Revenue scenarios assume throughput scales with request revenue. A zero throttled count does not prove an unlimited quota. Runs are not necessarily comparable.",
		Scenarios:          rows,
	}, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase7-cost", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("evidence-dir", "research/cpu-limits/phase4/evidence", "")
	reference := f.String("reference", "", "")
	nodes := f.Int("nodes", 0, "")
	hourly := f.Float64("hourly-node-cost", 0, "")
	rps := f.Float64("baseline-rps", 0, "")
	revenue := f.Float64("revenue-per-request", 0, "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	m, err := calculate(*dir, *reference, *nodes, *hourly)
	if err != nil {
		return err
	}
	if *rps != 0 || *revenue != 0 {
		if *rps <= 0 || *revenue <= 0 || math.IsNaN(*rps) || math.IsNaN(*revenue) || math.IsInf(*rps, 0) ||
			math.IsInf(*revenue, 0) {
			return errors.New("both economics inputs must be positive finite values")
		}
		m.BaselineRPS, m.RevenuePerRequest = rps, revenue
		for i := range m.Scenarios {
			value := m.Scenarios[i].PerformanceChange * *rps * *revenue * 3600 * 730
			if math.IsInf(value, 0) || math.IsNaN(value) {
				return errors.New("revenue scenario overflow")
			}
			m.Scenarios[i].RevenueChange = &value
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(m)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase7-cost:", err)
		os.Exit(1)
	}
}
