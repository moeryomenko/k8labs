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

func validateCostInput(reference string, nodes int, hourly float64) (float64, error) {
	if reference == "" || nodes < 1 || math.IsNaN(hourly) || math.IsInf(hourly, 0) || hourly <= 0 {
		return 0, errors.New("explicit reference, positive node count and hourly cost required")
	}

	monthly := float64(nodes) * hourly * 730
	if math.IsInf(monthly, 0) {
		return 0, errors.New("cost overflow")
	}

	return monthly, nil
}

func parseCostRow(path string) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var r evidence
	if err := json.Unmarshal(raw, &r); err != nil {
		return evidence{}, fmt.Errorf("%s: %w", path, err)
	}

	if r.ID == "" || r.Config.Name == "" || r.Config.Limit == "" || r.Exit == nil || *r.Exit != 0 ||
		r.Performance == nil ||
		r.Performance.Rate == nil {
		return evidence{}, fmt.Errorf("%s: incomplete run", path)
	}

	return r, nil
}

func costPeriodDeltas(r evidence) (map[string]uint64, error) {
	d := map[string]uint64{}

	for _, key := range []string{"nr_periods", "nr_throttled"} {
		a, aok := r.Before[key]

		b, bok := r.After[key]
		if !aok || !bok || b < a {
			return nil, fmt.Errorf("%s: missing or reset %s", r.ID, key)
		}

		d[key] = b - a
	}

	if d["nr_periods"] == 0 || d["nr_throttled"] > d["nr_periods"] {
		return nil, errors.New("invalid period counts")
	}

	return d, nil
}

func costScenarioFromRow(r evidence, seen map[string]bool, monthly float64) (scenario, float64, error) {
	if seen[r.ID] {
		return scenario{}, 0, errors.New("duplicate run identity")
	}

	seen[r.ID] = true

	rate := *r.Performance.Rate
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return scenario{}, 0, errors.New("invalid throughput")
	}

	d, err := costPeriodDeltas(r)
	if err != nil {
		return scenario{}, 0, err
	}

	ratio := float64(d["nr_throttled"]) / float64(d["nr_periods"])

	return scenario{
		ID:              r.ID,
		Config:          r.Config.Name,
		ConfiguredLimit: r.Config.Limit,
		Periods:         d["nr_periods"],
		Throttled:       d["nr_throttled"],
		Rate:            rate,
		ThrottleRatio:   ratio,
		Exposure:        monthly * ratio,
	}, rate, nil
}

func applyCostPerformanceChanges(rows []scenario, base float64) error {
	for i := range rows {
		rows[i].PerformanceChange = (rows[i].Rate - base) / base
		if math.IsInf(rows[i].PerformanceChange, 0) || math.IsNaN(rows[i].PerformanceChange) {
			return errors.New("performance comparison overflow")
		}
	}

	return nil
}

func calculate(dir, reference string, nodes int, hourly float64) (model, error) {
	var out model

	monthly, err := validateCostInput(reference, nodes, hourly)
	if err != nil {
		return out, err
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
		r, err := parseCostRow(path)
		if err != nil {
			return out, err
		}

		row, rate, err := costScenarioFromRow(r, seen, monthly)
		if err != nil {
			return out, err
		}

		rows = append(rows, row)
		rates[r.ID] = rate
	}

	base, ok := rates[reference]
	if !ok {
		return out, errors.New("reference run not present")
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	if err := applyCostPerformanceChanges(rows, base); err != nil {
		return out, err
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

func validCostEconomics(rps, revenue float64) bool {
	return rps > 0 && revenue > 0 && !math.IsNaN(rps) && !math.IsNaN(revenue) && !math.IsInf(rps, 0) &&
		!math.IsInf(revenue, 0)
}

func applyCostEconomics(m *model, rps, revenue float64) error {
	if rps == 0 && revenue == 0 {
		return nil
	}

	if !validCostEconomics(rps, revenue) {
		return errors.New("both economics inputs must be positive finite values")
	}

	m.BaselineRPS, m.RevenuePerRequest = &rps, &revenue
	for i := range m.Scenarios {
		value := m.Scenarios[i].PerformanceChange * rps * revenue * 3600 * 730
		if math.IsInf(value, 0) || math.IsNaN(value) {
			return errors.New("revenue scenario overflow")
		}

		m.Scenarios[i].RevenueChange = &value
	}

	return nil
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

	if err := applyCostEconomics(&m, *rps, *revenue); err != nil {
		return err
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
