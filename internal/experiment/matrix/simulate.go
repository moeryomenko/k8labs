package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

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
	reads    map[string]int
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
	return map[string]any{"samples": 2, "steal_pct_total": 0.0, "steal_pct_busy": 0.0, "ctxt": uint64(1), "preferred_changes": 0}, nil
}
func (o simObserver) Abort(context.Context) error {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.s.sampling = false
	return nil
}

func (s *simulated) identity(context.Context) (ownership.Identity, string, error) {
	return s.owner, "simulation-boot", nil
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
	return tuning.Observed{Owner: s.owner, BootID: "simulation-boot", Value: raw}, err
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
	s.groups[n] = tuning.GroupConfig{Weight: 100, CPUMax: "max 100000"}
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
	case "cpu", "wakeup", "periodic", "churn", "pingpong":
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
	v := uint64(s.reads[group] * 100)
	return tuning.CPUStat{"usage_usec": v, "user_usec": v / 2, "system_usec": v / 2, "nr_periods": v, "nr_throttled": v / 10, "throttled_usec": v / 10}, nil
}

type simProcess struct {
	state *simulated
	kind  string
	once  sync.Once
}

func (p *simProcess) Wait(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch p.kind {
	case "cpu":
		return []byte(`{"iterations":100,"threads":1}`), nil
	case "wakeup", "periodic", "pingpong":
		return []byte(`{"samples":10,"p50_us":1,"p99_us":2}`), nil
	case "churn":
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
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("simulation requires deadline")
	}
	var pairs [][2]string
	switch family {
	case "modes":
		for _, scenario := range scenarios.ModeScenarioNames() {
			for _, mode := range scenarios.ModeNames() {
				pairs = append(pairs, [2]string{scenario, mode})
			}
		}
	case "delta":
		for _, scenario := range scenarios.DeltaScenarioNames() {
			pairs = append(pairs, [2]string{scenario, "tasks"})
		}
	default:
		return nil, errors.New("unknown family")
	}
	var result []map[string]any
	for i, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp("", "k8labs-matrix-sim-")
		if err != nil {
			return nil, err
		}
		rows, runErr := simulateCell(ctx, family, pair[0], pair[1], dir, i)
		removeErr := os.RemoveAll(dir)
		if runErr != nil {
			return nil, runErr
		}
		if removeErr != nil {
			return nil, removeErr
		}
		result = append(result, rows...)
	}
	return result, nil
}
func simulateCell(ctx context.Context, family, scenario, mode, dir string, index int) ([]map[string]any, error) {
	owner := ownership.Identity{Installation: "sim", Network: "sim", ClusterUID: "sim", OwnerUID: "sim", Generation: 1}
	r := Request{Family: family, Scenario: scenario, Mode: mode, RunID: "simulation", Node: "simulation", Kernel: "simulation", WorkDir: dir, CPUs: 2, Rep: 1, ParentWeight: 300, Duration: .001, Binaries: map[string]string{}}
	for _, kind := range []string{"cpu", "wakeup", "periodic", "churn", "pingpong"} {
		r.Binaries[kind] = filepath.Join(dir, kind)
	}
	if family == "delta" {
		r.Arm = "custom-gov"
		r.ParentWeight = 10000
		r.Governor = tuning.GovernorConfig{Loaded: true, IntervalMS: 1000, High: 500, Low: 200}
	}
	p, err := Build(r)
	if err != nil {
		return nil, err
	}
	s := &simulated{owner: owner, parents: p.Parents, groups: map[string]tuning.GroupConfig{}, mode: "tasks", reads: map[string]int{}, barriers: map[string]bool{}}
	allowed := map[string]bool{"matrix-root": true}
	for _, g := range p.Groups {
		allowed[g.Name] = true
	}
	env := worker.GroupEnvironment{Base: s, FS: s, ConfigFS: s, Allowed: allowed, Identity: s.identity}
	cell := worker.Cell{Session: tuning.Session{Store: ownership.Store{Path: filepath.Join(dir, "journal")}, Env: env, Owner: owner, BootID: "simulation-boot"}, LeaseDir: dir, MarkerDir: dir, Node: "simulation", RunID: "simulation", ID: fmt.Sprintf("cell-%d", index), CleanupTimeout: time.Second}
	rows, err := Run(ctx, p, cell, s, s, simObserver{s}, func(_ context.Context, got Plan) error {
		if len(got.Parents) != len(p.Parents) {
			return errors.New("scope mismatch")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(s.groups) != 0 || s.active != 0 || s.mode != "tasks" || s.governor.Loaded {
		return nil, errors.New("simulated fixture not restored")
	}
	for _, row := range rows {
		row["synthetic"] = true
		row["campaign_eligible"] = false
	}
	return rows, nil
}
