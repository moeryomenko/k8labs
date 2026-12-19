package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
	"github.com/moeryomenko/k8labs/internal/experiment/worker"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type simulated struct {
	mu       sync.Mutex
	owner    ownership.Identity
	parents  map[string]string
	groups   map[string]tuning.GroupConfig
	mode     string
	governor tuning.GovernorConfig
	active   int
	reads    map[string]uint64
	barriers map[string]bool
	sampling bool
}
type simObserver struct{ s *simulated }

func (o simObserver) Start(context.Context) error {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()

	if o.s.sampling {
		return errors.New("sampler already started")
	}

	o.s.sampling = true

	return nil
}

func (o simObserver) Stop(context.Context) (map[string]any, error) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()

	if !o.s.sampling {
		return nil, errors.New("sampler not started")
	}

	o.s.sampling = false

	return map[string]any{
		"samples":           2,
		"steal_pct_total":   0.0,
		"steal_pct_busy":    0.0,
		"ctxt":              uint64(1),
		"preferred_changes": 0,
	}, nil
}

func (o simObserver) Abort(context.Context) error {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()

	o.s.sampling = false

	return nil
}

func (s *simulated) identity(context.Context) (ownership.Identity, string, error) {
	return s.owner, simulationBootLabel, nil
}

func (s *simulated) Inspect(_ context.Context, r tuning.Resource) (tuning.Observed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var value any

	switch r.Kind {
	case tuning.Mode:
		value = s.mode
	case tuning.Governor:
		value = s.governor
	default:
		return tuning.Observed{}, errors.New("unsupported simulated resource")
	}

	raw, err := json.Marshal(value)

	return tuning.Observed{Owner: s.owner, BootID: simulationBootLabel, Value: raw}, err
}

func (s *simulated) Write(_ context.Context, r tuning.Resource, old, next json.RawMessage, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if key == "" {
		return errors.New("missing key")
	}

	switch r.Kind {
	case tuning.Mode:
		var b, a string
		if json.Unmarshal(old, &b) != nil || json.Unmarshal(next, &a) != nil || b != s.mode {
			return errors.New("mode drift")
		}

		s.mode = a
	case tuning.Governor:
		var b, a tuning.GovernorConfig
		if json.Unmarshal(old, &b) != nil || json.Unmarshal(next, &a) != nil || b != s.governor {
			return errors.New("governor drift")
		}

		s.governor = a
	default:
		return errors.New("unsupported simulated write")
	}

	return nil
}

func (s *simulated) Fence(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.active != 0 {
		return errors.New("simulated tasks remain")
	}

	return nil
}

func (s *simulated) Present(_ context.Context, n string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, ok := s.groups[n]

	return ok, nil
}

func (s *simulated) Create(_ context.Context, n string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.groups[n]; ok {
		return errors.New("group exists")
	}

	if parent := s.parents[n]; parent != "" {
		p, ok := s.groups[parent]
		if !ok || !p.Subtree {
			return errors.New("parent unavailable")
		}
	}

	s.groups[n] = tuning.GroupConfig{Weight: 100, CPUMax: unlimitedCPUQuota}

	return nil
}

func (s *simulated) Remove(_ context.Context, n string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for child, parent := range s.parents {
		if parent == n {
			if _, ok := s.groups[child]; ok {
				return errors.New("child remains")
			}
		}
	}

	if s.active != 0 {
		return errors.New("tasks remain")
	}

	if _, ok := s.groups[n]; !ok {
		return errors.New("group missing")
	}

	delete(s.groups, n)

	return nil
}

func (s *simulated) ReadConfig(_ context.Context, n string) (tuning.GroupConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.groups[n]
	if !ok {
		return c, errors.New("group missing")
	}

	return c, nil
}

func (s *simulated) WriteConfig(_ context.Context, n string, b, a tuning.GroupConfig, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if key == "" || s.groups[n] != b {
		return errors.New("config drift")
	}

	s.groups[n] = a

	return nil
}

func (s *simulated) Allows(kind string) bool {
	switch kind {
	case fieldCpu, workloadWakeup, modePeriodic, workloadChurn, workloadPingpong:
		return true
	}

	return false
}

func (s *simulated) Start(_ context.Context, group, kind string, _ []string) (worker.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.groups[group]; !ok {
		return nil, errors.New("missing owned group")
	}

	s.active++

	return &simProcess{state: s, kind: kind}, nil
}

func (s *simulated) Release(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.barriers[path] {
		return errors.New("barrier replay")
	}

	s.barriers[path] = true

	return nil
}

func (s *simulated) ReadCounters(_ context.Context, group string) (tuning.CPUStat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.groups[group]; !ok {
		return nil, errors.New("missing group")
	}

	s.reads[group]++
	v := s.reads[group] * 100

	return tuning.CPUStat{
		"usage_usec":     v,
		"user_usec":      v / 2,
		"system_usec":    v / 2,
		"nr_periods":     v,
		"nr_throttled":   v / 10,
		"throttled_usec": v / 10,
	}, nil
}

type simProcess struct {
	state *simulated
	kind  string
	once  sync.Once
	sched uint64
}

func (p *simProcess) SchedulerCounters(ctx context.Context) (worker.SchedulerCounters, error) {
	if err := ctx.Err(); err != nil {
		return worker.SchedulerCounters{}, err
	}

	p.sched++

	return worker.SchedulerCounters{Migrations: p.sched, NonPreferred: p.sched}, nil
}

func (p *simProcess) Wait(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	switch p.kind {
	case fieldCpu:
		return []byte(`{"iterations":100,"threads":1}`), nil
	case workloadWakeup, modePeriodic, workloadPingpong:
		return []byte(`{"samples":10,"p50_us":1,"p99_us":2}`), nil
	case workloadChurn:
		return []byte(`{"created":10,"completed":10}`), nil
	}

	return nil, errors.New("unsupported simulated workload")
}

func (p *simProcess) Stop(context.Context) error {
	p.once.Do(func() { p.state.mu.Lock(); defer p.state.mu.Unlock(); p.state.active-- })
	return nil
}

// Simulate runs the complete selected matrix through the journaled cell and
// in-memory adapters. Every result is synthetic and cannot qualify a campaign.
func Simulate(ctx context.Context, family string) ([]map[string]any, error) {
	return SimulateSelected(ctx, Selection{Family: family, Reps: 1, Seed: 20261024, Arm: modeCustomGov})
}

type Selection struct {
	Family           string
	Scenarios, Modes []string
	Arm, Block       string
	Reps             int
	Seed             int64
}

// SimulateSelected preserves the seeded matrix ordering while using only
// synthetic adapters. A failed cell yields no result set.
func SimulateSelected(ctx context.Context, sel Selection) ([]map[string]any, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("simulation requires deadline")
	}

	if sel.Reps < 1 || sel.Reps > 10 || sel.Seed > math.MaxInt64-int64(sel.Reps) {
		return nil, errors.New("invalid simulation repetitions or seed")
	}

	available, err := configureSelectionFamily(&sel)
	if err != nil {
		return nil, err
	}

	if len(sel.Scenarios) == 0 {
		sel.Scenarios = available
	}

	if err := validateSelectedScenarios(sel, available); err != nil {
		return nil, err
	}

	var result []map[string]any

	index := 0
	for rep := 1; rep <= sel.Reps; rep++ {
		rows, nextIndex, err := simulateSelectionRep(ctx, sel, rep, index)
		if err != nil {
			return nil, err
		}

		result = append(result, rows...)
		index = nextIndex
	}

	return result, nil
}

func configureSelectionFamily(sel *Selection) ([]string, error) {
	var available []string

	switch sel.Family {
	case modesLabel:
		available = scenarios.ModeScenarioNames()

		if len(sel.Modes) == 0 {
			sel.Modes = scenarios.ModeNames()
		}

		if err := validateSelection(sel.Modes, scenarios.ModeNames()); err != nil {
			return nil, err
		}
	case deltaLabel:
		available = scenarios.DeltaScenarioNames()

		if sel.Block == "" {
			sel.Block = "01"
		}

		if len(sel.Block) > 16 || strings.Trim(sel.Block, "0123456789") != "" {
			return nil, errors.New("invalid block")
		}

		if sel.Arm == "" {
			sel.Arm = modeCustomGov
		}

		if err := validateSelection([]string{sel.Arm}, scenarios.DeltaArms()); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unknown family")
	}

	return available, nil
}

func simulateSelectionRep(
	ctx context.Context,
	sel Selection,
	rep, index int,
) (result []map[string]any, finalIndex int, err error) {
	order := selectionOrder(sel)
	seed := sel.Seed + int64(rep)
	u := legacyrand.SeedMagnitude(seed)
	rng := legacyrand.New(u)
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	pairs := selectionPairs(sel, order)
	next := index

	for _, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return nil, next, err
		}

		rows, nextIndex, pairErr := simulateSelectionPair(ctx, sel, pair, order, next, rep)
		if pairErr != nil {
			return nil, next, pairErr
		}

		result = append(result, rows...)
		next = nextIndex
	}

	return result, next, nil
}

func selectionOrder(sel Selection) []string {
	order := append([]string(nil), sel.Scenarios...)
	if sel.Family == modesLabel {
		order = append([]string(nil), sel.Modes...)
	}

	return order
}

func selectionPairs(sel Selection, order []string) [][2]string {
	pairs := [][2]string{}

	if sel.Family == modesLabel {
		for _, mode := range order {
			for _, scenario := range sel.Scenarios {
				pairs = append(pairs, [2]string{scenario, mode})
			}
		}

		return pairs
	}

	for _, scenario := range order {
		pairs = append(pairs, [2]string{scenario, tasksLabel})
	}

	return pairs
}

func simulateSelectionPair(
	ctx context.Context,
	sel Selection,
	pair [2]string,
	order []string,
	index, rep int,
) (rows []map[string]any, nextIndex int, err error) {
	dir, err := os.MkdirTemp("", "k8labs-matrix-sim-")
	if err != nil {
		return nil, index, err
	}

	var runErr error

	rows, runErr = simulateCell(ctx, sel.Family, pair[0], pair[1], sel.Arm, sel.Block, dir, index, rep)
	removeErr := os.RemoveAll(dir)

	if runErr != nil {
		return nil, index, runErr
	}

	if removeErr != nil {
		return nil, index, removeErr
	}

	joined := strings.Join(order, ",")

	for _, row := range rows {
		if sel.Family == modesLabel {
			row["mode_order"] = joined
		} else {
			row["scenario_order"] = joined
		}
	}

	return rows, index + 1, nil
}

func validateSelectedScenarios(sel Selection, available []string) error {
	if err := validateSelection(sel.Scenarios, available); err != nil {
		return err
	}

	if sel.Family == deltaLabel && sel.Arm != modeCustomGov && sel.Arm != modeCustomNogov {
		for _, name := range sel.Scenarios {
			if name == "steal" {
				return errors.New("steal requires governor arm")
			}
		}
	}

	return nil
}

func validateSelection(values, available []string) error {
	valid := map[string]bool{}
	for _, v := range available {
		valid[v] = true
	}

	seen := map[string]bool{}
	for _, v := range values {
		if !valid[v] || seen[v] {
			return fmt.Errorf("invalid or duplicate selection %q", v)
		}

		seen[v] = true
	}

	if len(values) == 0 {
		return errors.New("empty selection")
	}

	return nil
}

func simulateCell(
	ctx context.Context,
	family, scenario, mode, arm, block, dir string,
	index, rep int,
) ([]map[string]any, error) {
	owner := ownership.Identity{
		Installation: modeSim,
		Network:      modeSim,
		ClusterUID:   modeSim,
		OwnerUID:     modeSim,
		Generation:   1,
	}

	r := Request{
		Family:       family,
		Scenario:     scenario,
		Mode:         mode,
		RunID:        modeSimulation,
		Node:         modeSimulation,
		Kernel:       modeSimulation,
		WorkDir:      dir,
		CPUs:         2,
		Rep:          rep,
		ParentWeight: 300,
		Duration:     .001,
		Binaries:     map[string]string{},
	}
	for _, kind := range []string{fieldCpu, workloadWakeup, modePeriodic, workloadChurn, workloadPingpong} {
		r.Binaries[kind] = filepath.Join(dir, kind)
	}

	if family == deltaLabel {
		r.Arm = arm
		r.Block = block
		r.ParentWeight = 10000
		r.Governor = tuning.GovernorConfig{Loaded: true, IntervalMS: 1000, High: 500, Low: 200}
	}

	p, err := Build(r)
	if err != nil {
		return nil, err
	}

	s := &simulated{
		owner:    owner,
		parents:  p.Parents,
		groups:   map[string]tuning.GroupConfig{},
		mode:     tasksLabel,
		reads:    map[string]uint64{},
		barriers: map[string]bool{},
	}

	allowed := map[string]bool{matrixRootLabel: true}
	for _, g := range p.Groups {
		allowed[g.Name] = true
	}

	env := worker.GroupEnvironment{Base: s, FS: s, ConfigFS: s, Allowed: allowed, Identity: s.identity}
	cell := worker.Cell{
		Session: tuning.Session{
			Store:  ownership.Store{Path: filepath.Join(dir, "journal")},
			Env:    env,
			Owner:  owner,
			BootID: simulationBootLabel,
		},
		LeaseDir:       dir,
		MarkerDir:      dir,
		Node:           modeSimulation,
		RunID:          modeSimulation,
		ID:             fmt.Sprintf("cell-%d", index),
		CleanupTimeout: time.Second,
	}

	rows, err := Run(ctx, p, cell, s, s, simObserver{s}, func(_ context.Context, got Plan) error {
		if len(got.Parents) != len(p.Parents) {
			return errors.New("scope mismatch")
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if dirtySimulation(s) {
		return nil, errors.New("simulated fixture not restored")
	}

	for _, row := range rows {
		row["synthetic"] = true
		row["campaign_eligible"] = false
	}

	return rows, nil
}

func dirtySimulation(s *simulated) bool {
	return len(s.groups) != 0 || s.active != 0 || s.mode != tasksLabel || s.governor.Loaded
}
