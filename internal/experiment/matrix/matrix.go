// Package matrix builds and runs owned scheduling-study cells through injected
// fenced adapters. It does not install a production dispatcher.
package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"

	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
	"github.com/moeryomenko/k8labs/internal/experiment/worker"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

type Request struct {
	Family, Scenario, Mode, Arm, Block, RunID, Node, Kernel, WorkDir, CPUSet string
	CPUs, Rep, ParentWeight                                                  int
	Duration, Warmup                                                         float64
	Binaries                                                                 map[string]string
	Governor                                                                 tuning.GovernorConfig
}

func jsonConfig(c tuning.GroupConfig) (json.RawMessage, error) { return json.Marshal(c) }
func addWorkload(p *Plan, group, kind string, s scenarios.DeltaWorkload) error {
	path := p.Request.Binaries[kind]

	w := worker.Workload{
		Kind:         kind,
		Group:        group,
		Binary:       path,
		Output:       filepath.Join(p.Request.WorkDir, fmt.Sprintf("%s-%s-%d.json", group, kind, len(p.Workloads))),
		LoadBarrier:  filepath.Join(p.Request.WorkDir, "go-load"),
		ProbeBarrier: filepath.Join(p.Request.WorkDir, "go-probe"),
		Threads:      s.Threads,
		IntervalUS:   s.IntervalUS,
		PeriodUS:     s.PeriodUS,
		BurnUS:       s.BurnUS,
		Rate:         s.Rate,
		WorkUS:       s.WorkUS,
		CPUs:         p.Request.CPUs,
		Duration:     p.Request.Duration,
		Warmup:       p.Request.Warmup,
	}
	if _, err := w.Command(); err != nil {
		return err
	}

	p.Workloads = append(p.Workloads, w)

	return nil
}

// Run validates the compiled plan, verifies its externally owned scope, then
// executes one measured cell. Results are returned only after verified cleanup.
func Run(
	ctx context.Context,
	p Plan,
	cell worker.Cell,
	backend worker.Backend,
	counters worker.CounterReader,
	observer worker.MeasurementObserver,
	verify func(context.Context, Plan) error,
) ([]map[string]any, error) {
	expected, err := Build(p.Request)
	if err != nil {
		return nil, err
	}

	if err := validateRunPlan(ctx, p, cell, observer, verify, expected); err != nil {
		return nil, err
	}

	cell.Mode = p.Request.Mode
	cell.Group = matrixRootLabel

	cell.Groups = []string{matrixRootLabel}
	for _, g := range p.Groups {
		cell.Groups = append(cell.Groups, g.Name)
	}

	cell.Configs = p.Configs
	cell.Governor = p.Governor
	cell.RequireGovernorUnloaded = p.RequireGovernorUnloaded

	report, err := (worker.Batch{Cell: cell, Backend: backend, Workloads: p.Workloads, Observer: observer}).RunMeasured(
		ctx,
		counters,
	)
	if err != nil {
		return nil, err
	}

	merged := map[string]map[string]any{}
	if err := mergeWorkloadRows(report, merged); err != nil {
		return nil, err
	}

	rows := make([]map[string]any, 0, len(p.Groups))
	for _, g := range p.Groups {
		r, rErr := buildMeasurementRow(p, report, g)
		if rErr != nil {
			return nil, rErr
		}

		for k, v := range merged[g.Name] {
			if _, exists := r[k]; exists {
				return nil, fmt.Errorf("workload overlaps identity field %s", k)
			}

			r[k] = v
		}

		rows = append(rows, r)
	}

	return appendSystemObservation(p, report, rows)
}

func validateRunPlan(
	ctx context.Context,
	p Plan,
	cell worker.Cell,
	observer worker.MeasurementObserver,
	verify func(context.Context, Plan) error,
	expected Plan,
) error {
	if !reflect.DeepEqual(expected, p) {
		return errors.New("matrix plan changed")
	}

	if cell.RunID != p.Request.RunID || cell.Node != p.Request.Node {
		return errors.New("cell identity does not match plan")
	}

	if verify == nil {
		return errors.New("missing ownership scope verifier")
	}

	if p.Request.Family == deltaLabel &&
		(observer == nil || (reflect.ValueOf(observer).Kind() == reflect.Pointer && reflect.ValueOf(observer).IsNil())) {
		return errors.New("delta requires system observations")
	}

	if err := verify(ctx, p); err != nil {
		return err
	}

	return nil
}

func buildMeasurementRow(p Plan, report worker.BatchReport, g Group) (map[string]any, error) {
	c, ok := report.GroupCounters[g.Name]
	if !ok {
		return nil, fmt.Errorf("missing counters for %s", g.Name)
	}

	r := map[string]any{
		"run_id":          p.Request.RunID,
		"node":            p.Request.Node,
		"kernel":          p.Request.Kernel,
		"cpus":            p.Request.CPUs,
		"mode":            p.Request.Mode,
		"arm":             p.Request.Arm,
		"scenario":        p.Request.Scenario,
		"rep":             p.Request.Rep,
		fieldGroup:        g.Name,
		"kind":            g.Kind,
		"parent":          g.Parent,
		"weight":          g.Weight,
		"threads":         g.Threads,
		"cpu_max":         p.Configs[g.Name].CPUMax,
		"cpu_weight_read": p.Configs[g.Name].Weight,
		fieldElapsedS:     report.Elapsed.Seconds(),
	}
	if p.Request.Family == deltaLabel {
		r["block"] = p.Request.Block
	}

	if g.Parent == matrixRootLabel {
		r["parent"] = ""
	}

	for _, k := range []string{"usage_usec", "user_usec", "system_usec", "nr_periods", "nr_throttled", "throttled_usec"} {
		r[k] = c[k]
	}

	if p.Request.Family == deltaLabel {
		elapsed := report.Elapsed.Seconds()
		if elapsed <= 0 {
			return nil, errors.New("invalid measurement elapsed time")
		}

		usage := float64(c["usage_usec"])
		r["share_pct"] = 100 * usage / (elapsed * float64(p.Request.CPUs) * 1e6)
		r["delivered_cpu_pct"] = 100 * usage / (elapsed * 1e6)

		periods := c["nr_periods"]
		if c["nr_throttled"] > periods {
			return nil, errors.New("invalid throttled periods")
		}

		rate := 0.0
		if periods > 0 {
			rate = 100 * float64(c["nr_throttled"]) / float64(periods)
		}

		r["throttled_period_pct"] = rate

		throttled := 0.0
		if usage > 0 {
			throttled = 100 * float64(c["throttled_usec"]) / usage
		}

		r["throttled_usage_pct"] = throttled
	}

	return r, nil
}

func mergeWorkloadRows(report worker.BatchReport, merged map[string]map[string]any) error {
	for _, r := range report.Rows {
		name, ok := r[fieldGroup].(string)
		if !ok {
			return errors.New("missing workload group")
		}

		if merged[name] == nil {
			merged[name] = map[string]any{}
		}

		for k, v := range r {
			if k == fieldGroup || k == fieldElapsedS {
				continue
			}

			if _, exists := merged[name][k]; exists {
				return fmt.Errorf("duplicate workload field %s", k)
			}

			merged[name][k] = v
		}
	}

	return nil
}

func appendSystemObservation(p Plan, report worker.BatchReport, rows []map[string]any) ([]map[string]any, error) {
	if p.Request.Family == deltaLabel {
		if len(report.System) == 0 {
			return nil, errors.New("missing system observation")
		}

		system := map[string]any{
			"run_id":      p.Request.RunID,
			"node":        p.Request.Node,
			"kernel":      p.Request.Kernel,
			"cpus":        p.Request.CPUs,
			"mode":        p.Request.Mode,
			"arm":         p.Request.Arm,
			"scenario":    p.Request.Scenario,
			"rep":         p.Request.Rep,
			fieldGroup:    "system",
			"kind":        "system",
			fieldElapsedS: report.Elapsed.Seconds(),
		}

		system["block"] = p.Request.Block
		if report.Scheduler != nil {
			system["pingpong_migrations"] = report.Scheduler.Migrations
			system["pingpong_non_preferred_migrations"] = report.Scheduler.NonPreferred
		}

		for k, v := range report.System {
			if _, exists := system[k]; exists {
				return nil, fmt.Errorf("system observation overlaps %s", k)
			}

			system[k] = v
		}

		if report.Governor == nil {
			return nil, errors.New("missing governor readback")
		}

		system["governor_loaded"] = report.Governor.Loaded
		system["governor_params"] = map[string]int{
			"interval_ms":    report.Governor.IntervalMS,
			"high_threshold": report.Governor.High,
			"low_threshold":  report.Governor.Low,
		}
		rows = append(rows, system)
	}

	return rows, nil
}

type Group struct {
	Name, Parent, Kind string
	Weight, Threads    int
	CPUMax             string
	Subtree            bool
}
type Plan struct {
	Request                 Request
	Groups                  []Group
	Parents                 map[string]string
	Configs                 map[string]tuning.GroupConfig
	Workloads               []worker.Workload
	Governor                *tuning.GovernorConfig
	RequireGovernorUnloaded bool
}

// Build validates the entire cell before any fixture effect.
func Build(r Request) (Plan, error) {
	var p Plan
	if err := validateMatrixRequest(r); err != nil {
		return p, err
	}

	p = Plan{
		Request:   r,
		Parents:   map[string]string{},
		Configs:   map[string]tuning.GroupConfig{},
		Groups:    []Group{},
		Workloads: []worker.Workload{},
	}

	add := initializeGroupBuilder(&r, &p)
	if err := populateMatrixPlan(r, &p, add); err != nil {
		return Plan{}, err
	}

	if err := validatePlanConfiguration(&p); err != nil {
		return Plan{}, err
	}

	return p, nil
}

func validateMatrixRequest(r Request) error {
	if r.Family != modesLabel && r.Family != deltaLabel {
		return errors.New("unknown matrix family")
	}

	if invalidMatrixIdentity(&r) || invalidMatrixDuration(&r) {
		return errors.New("invalid matrix request")
	}

	_, err := scenarios.ModeMultiplier(r.Mode, 1, r.CPUs)

	return err
}

func populateMatrixPlan(
	r Request,
	p *Plan,
	add func(g Group, kind string, w scenarios.DeltaWorkload) error,
) error {
	switch r.Family {
	case modesLabel:
		return addModeGroups(r, add)
	case deltaLabel:
		if err := validateDeltaArm(r); err != nil {
			return err
		}

		return configureDeltaGroups(&r, p, add)
	}

	return nil
}

func invalidMatrixIdentity(r *Request) bool {
	return r.RunID == "" || r.Node == "" || r.Kernel == "" || r.CPUs < 1 || r.Rep < 1 || r.ParentWeight < 1 ||
		r.ParentWeight > 10000 ||
		!filepath.IsAbs(r.WorkDir) ||
		filepath.Clean(r.WorkDir) != r.WorkDir
}

func invalidMatrixDuration(r *Request) bool {
	return r.Duration <= 0 || r.Warmup < 0 || r.Duration+r.Warmup > 3600 || math.IsNaN(r.Duration) ||
		math.IsNaN(r.Warmup) ||
		math.IsInf(r.Duration, 0) ||
		math.IsInf(r.Warmup, 0)
}

func initializeGroupBuilder(r *Request, p *Plan) func(g Group, kind string, w scenarios.DeltaWorkload) error {
	root := matrixRootLabel
	p.Configs[root] = tuning.GroupConfig{
		Weight:  r.ParentWeight,
		CPUMax:  unlimitedCPUQuota,
		CPUSet:  r.CPUSet,
		Subtree: true,
	}
	add := func(g Group, kind string, w scenarios.DeltaWorkload) error {
		if _, exists := p.Configs[g.Name]; exists {
			return errors.New("duplicate group")
		}

		if g.Parent == "" {
			g.Parent = root
		}

		if _, exists := p.Configs[g.Parent]; !exists {
			return errors.New("parent must precede child")
		}

		p.Parents[g.Name] = g.Parent

		limit := g.CPUMax
		if limit == "" {
			limit = unlimitedCPUQuota
		}

		p.Configs[g.Name] = tuning.GroupConfig{Weight: g.Weight, CPUMax: limit, Subtree: g.Subtree}

		p.Groups = append(p.Groups, g)
		if kind != "" && kind != "none" {
			return addWorkload(p, g.Name, kind, w)
		}

		return nil
	}

	return add
}

func validatePlanConfiguration(p *Plan) error {
	for name, c := range p.Configs {
		raw, err := jsonConfig(c)
		if err != nil {
			return err
		}

		if err := tuning.Validate(tuning.Resource{Kind: tuning.CgroupConfig, Name: name}, raw); err != nil {
			return err
		}
	}

	if p.Governor != nil {
		raw, err := json.Marshal(p.Governor)
		if err != nil {
			return err
		}

		if err := tuning.Validate(tuning.Resource{Kind: tuning.Governor}, raw); err != nil {
			return err
		}
	}

	if len(p.Workloads) == 0 {
		return errors.New("scenario has no workloads")
	}

	return nil
}

func configureDeltaGroups(r *Request, p *Plan, add func(g Group, kind string, w scenarios.DeltaWorkload) error) error {
	groups, err := scenarios.DeltaGroups(r.Scenario)
	if err != nil {
		return err
	}

	for _, g := range groups {
		if err := add(Group{Name: g.Name, Kind: fieldGroup, Weight: g.Weight, CPUMax: g.CPUMax}, "", scenarios.DeltaWorkload{}); err != nil {
			return err
		}

		for _, w := range g.Workloads {
			if err := addWorkload(p, g.Name, w.Kind, w); err != nil {
				return err
			}
		}
	}

	switch r.Arm {
	case "stock", "custom":
		p.RequireGovernorUnloaded = true
	case modeCustomNogov:
		p.Governor = &tuning.GovernorConfig{}
	case modeCustomGov:
		v := r.Governor
		if !v.Loaded {
			return errors.New("governor arm requires loaded settings")
		}

		p.Governor = &v
	}

	return nil
}

func addModeGroups(r Request, add func(g Group, kind string, w scenarios.DeltaWorkload) error) error {
	groups, err := scenarios.ModeGroups(r.Scenario)
	if err != nil {
		return err
	}

	for _, g := range groups {
		kind := g.Workload
		if kind == "latency" {
			kind = workloadWakeup
		}

		if err := add(Group{Name: g.Name, Parent: g.Parent, Kind: g.Kind, Weight: g.Weight, Threads: g.Threads, CPUMax: g.CPUMax, Subtree: g.Subtree}, kind, scenarios.DeltaWorkload{Kind: kind, Threads: g.Threads, IntervalUS: 1000}); err != nil {
			return err
		}
	}

	return nil
}

func validateDeltaArm(r Request) error {
	if r.Arm != "stock" && r.Arm != "custom" && r.Arm != modeCustomNogov && r.Arm != modeCustomGov {
		return errors.New("unknown delta arm")
	}

	if r.Scenario == "steal" && r.Arm != modeCustomNogov && r.Arm != modeCustomGov {
		return errors.New("steal requires governor arm")
	}

	return nil
}
