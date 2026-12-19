package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

// Process is a started workload controlled by an injected backend. Stop must
// be idempotent and verify termination; Wait must honor its context.
type Process interface {
	Wait(context.Context) ([]byte, error)
	Stop(context.Context) error
}

// SchedulerCounterProcess returns fresh counters for the same owned process.
type SchedulerCounterProcess interface {
	SchedulerCounters(context.Context) (SchedulerCounters, error)
}

// Backend starts only preverified executables in the supplied owned group and
// releases its preconfigured barriers. No production backend is installed.
type Backend interface {
	Allows(string) bool
	Start(context.Context, string, string, []string) (Process, error)
	Release(context.Context, string) error
}

type Batch struct {
	Cell      Cell
	Backend   Backend
	Workloads []Workload
	Observer  MeasurementObserver
}

// MeasurementObserver owns a bounded sampler; Abort must stop it even after
// cancellation. Stop returns only verified observations from this window.
type MeasurementObserver interface {
	Start(context.Context) error
	Stop(context.Context) (map[string]any, error)
	Abort(context.Context) error
}

type CounterReader interface {
	ReadCounters(context.Context, string) (tuning.CPUStat, error)
}
type ConfigReader interface {
	ReadConfig(context.Context, string) (tuning.GroupConfig, error)
}
type BatchReport struct {
	Rows          []map[string]any
	Counters      tuning.CPUStat
	GroupCounters map[string]tuning.CPUStat
	Elapsed       time.Duration
	System        map[string]any
	Governor      *tuning.GovernorConfig
	Scheduler     *SchedulerCounters
}

// Run prepares every command before effects, starts one owned cell once,
// releases load and probe barriers in order, collects outputs, and stops all
// children before the cell fence and restoration run. The backend must enforce
// executable digests and group membership; this package supplies no live one.
func (b Batch) Run(ctx context.Context) (rows []map[string]any, err error) {
	report, err := b.execute(ctx, nil)
	return report.Rows, err
}

// RunMeasured also brackets the measurement window with fresh counter reads.
// Counter resets and failed reads invalidate the cell rather than becoming zero.
func (b Batch) RunMeasured(ctx context.Context, counters CounterReader) (BatchReport, error) {
	if nilValue(counters) {
		return BatchReport{}, errors.New("missing counter reader")
	}

	return b.execute(ctx, counters)
}

type batchBaselines struct {
	before           map[string]tuning.CPUStat
	schedulerBefore  *SchedulerCounters
	schedulerProcess SchedulerCounterProcess
}

func (b Batch) execute(ctx context.Context, counters CounterReader) (report BatchReport, err error) {
	if err := b.validateBatchInputs(counters); err != nil {
		return report, err
	}

	commands, groups, workloadGroups, first, err := b.prepareBatchCommands()
	if err != nil {
		return report, err
	}

	var dispatchReport BatchReport

	err = b.Cell.Run(ctx, func(runCtx context.Context, _ string) error {
		var e error

		dispatchReport, e = b.dispatch(runCtx, counters, commands, groups, workloadGroups, first)

		return e
	})
	if err != nil {
		return BatchReport{}, err
	}

	return dispatchReport, nil
}

func (b Batch) validateBatchInputs(counters CounterReader) error {
	if !nilValue(b.Observer) && nilValue(counters) {
		return errors.New("observer requires measured counter window")
	}

	if nilValue(b.Backend) || len(b.Workloads) == 0 || len(b.Workloads) > 32 {
		return errors.New("invalid workload batch")
	}

	if len(b.Cell.Configs) > 0 {
		if _, ok := counters.(ConfigReader); !ok {
			return errors.New("configured groups require readback")
		}
	}

	if b.Workloads[0].LoadBarrier == b.Workloads[0].ProbeBarrier {
		return errors.New("batch barriers must be distinct")
	}

	return nil
}

func (b Batch) prepareBatchCommands() (
	commands [][]string,
	groups []string,
	workloadGroups []string,
	first Workload,
	err error,
) {
	first = b.Workloads[0]
	commands = make([][]string, 0, len(b.Workloads))
	groups = b.batchGroups()
	allowed := groupSet(groups)
	workloadGroups = make([]string, 0, len(b.Workloads))
	outputs := map[string]bool{}

	for i := range b.Workloads {
		w := &b.Workloads[i]

		group, e := b.validateWorkload(*w, first, allowed, outputs)
		if e != nil {
			return nil, nil, nil, Workload{}, e
		}

		command, e := w.Command()
		if e != nil {
			return nil, nil, nil, Workload{}, e
		}

		workloadGroups = append(workloadGroups, group)
		commands = append(commands, command)
	}

	return commands, groups, workloadGroups, first, nil
}

func (b Batch) batchGroups() []string {
	if len(b.Cell.Groups) == 0 {
		return []string{b.Cell.Group}
	}

	return b.Cell.Groups
}

func groupSet(groups []string) map[string]bool {
	allowed := map[string]bool{}
	for _, g := range groups {
		allowed[g] = true
	}

	return allowed
}

func (b Batch) validateWorkload(
	w Workload,
	first Workload,
	allowed map[string]bool,
	outputs map[string]bool,
) (string, error) {
	if !b.Backend.Allows(w.Kind) {
		return "", errors.New("workload unsupported by backend")
	}

	group := w.Group
	if group == "" {
		group = b.Cell.Group
	}

	if !allowed[group] {
		return "", errors.New("workload group is not owned")
	}

	if !sameWorkloadTiming(w, first) {
		return "", errors.New("inconsistent batch timing or barriers")
	}

	if outputs[w.Output] || w.Output == w.LoadBarrier || w.Output == w.ProbeBarrier {
		return "", errors.New("duplicate or reserved workload output")
	}

	outputs[w.Output] = true

	return group, nil
}

func sameWorkloadTiming(w, first Workload) bool {
	return w.LoadBarrier == first.LoadBarrier && w.ProbeBarrier == first.ProbeBarrier &&
		w.Warmup == first.Warmup && w.Duration == first.Duration
}

func (b Batch) dispatch(
	ctx context.Context,
	counters CounterReader,
	commands [][]string,
	groups []string,
	workloadGroups []string,
	first Workload,
) (report BatchReport, dispatchErr error) {
	var procs []Process

	observerStarted := false
	defer func() { dispatchErr = b.stopDispatchProcesses(procs, observerStarted, dispatchErr) }()

	procs, err := b.startBatchWorkloads(ctx, commands, workloadGroups)
	if err != nil {
		return report, err
	}

	if err := b.releaseAndWarmup(ctx, first); err != nil {
		return report, err
	}

	observerStarted, err = b.startObserver(ctx)
	if err != nil {
		return report, err
	}

	baselines, err := b.readBaselines(ctx, counters, procs, groups)
	if err != nil {
		return report, err
	}

	if err := b.measureWindow(ctx, counters, first, groups, baselines, &report); err != nil {
		return report, err
	}

	if observerStarted {
		system, err := b.Observer.Stop(ctx)
		if err != nil {
			return report, err
		}

		report.System = system
		observerStarted = false
	}

	if err := b.waitWorkloads(ctx, procs, workloadGroups, first, &report); err != nil {
		return report, err
	}

	return report, nil
}

func (b Batch) stopDispatchProcesses(procs []Process, observerStarted bool, dispatchErr error) error {
	stop, cancel := context.WithTimeout(context.Background(), b.Cell.CleanupTimeout)
	defer cancel()

	if observerStarted {
		if e := b.Observer.Abort(stop); e != nil {
			dispatchErr = errors.Join(dispatchErr, fmt.Errorf("stop observer: %w", e))
		}
	}

	for i := len(procs) - 1; i >= 0; i-- {
		if e := procs[i].Stop(stop); e != nil {
			dispatchErr = errors.Join(dispatchErr, fmt.Errorf("stop workload %d: %w", i, e))
		}
	}

	return dispatchErr
}

func (b Batch) startBatchWorkloads(
	ctx context.Context,
	commands [][]string,
	workloadGroups []string,
) ([]Process, error) {
	var procs []Process

	for i, cmd := range commands {
		p, e := b.Backend.Start(ctx, workloadGroups[i], b.Workloads[i].Kind, cmd)
		if e != nil {
			return procs, fmt.Errorf("start workload %d: %w", i, e)
		}

		if nilValue(p) {
			return procs, errors.New("backend returned no process")
		}

		procs = append(procs, p)
	}

	return procs, nil
}

func (b Batch) releaseAndWarmup(ctx context.Context, first Workload) error {
	if err := b.Backend.Release(ctx, first.LoadBarrier); err != nil {
		return err
	}

	timer := time.NewTimer(time.Duration(first.Warmup * float64(time.Second)))
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}

	return nil
}

func (b Batch) startObserver(ctx context.Context) (bool, error) {
	if nilValue(b.Observer) {
		return false, nil
	}

	if err := b.Observer.Start(ctx); err != nil {
		return false, err
	}

	return true, nil
}

func (b Batch) readBaselines(
	ctx context.Context,
	counters CounterReader,
	procs []Process,
	groups []string,
) (baselines batchBaselines, err error) {
	before := map[string]tuning.CPUStat{}

	var (
		schedulerBefore  *SchedulerCounters
		schedulerProcess SchedulerCounterProcess
	)

	for i := range b.Workloads {
		workload := &b.Workloads[i]
		if workload.Kind != workloadPingpong || counters == nil {
			continue
		}

		if schedulerProcess != nil {
			return batchBaselines{}, errors.New("multiple pingpong processes")
		}

		var ok bool

		schedulerProcess, ok = procs[i].(SchedulerCounterProcess)
		if !ok {
			return batchBaselines{}, errors.New("missing fenced scheduler counter reader")
		}

		v, e := schedulerProcess.SchedulerCounters(ctx)
		if e != nil {
			return batchBaselines{}, e
		}

		schedulerBefore = &v
	}

	if counters != nil {
		if err := readGroupCounters(ctx, counters, groups, before); err != nil {
			return batchBaselines{}, err
		}
	}

	return batchBaselines{
		before:           before,
		schedulerBefore:  schedulerBefore,
		schedulerProcess: schedulerProcess,
	}, nil
}

func readGroupCounters(
	ctx context.Context,
	counters CounterReader,
	groups []string,
	before map[string]tuning.CPUStat,
) error {
	for _, group := range groups {
		v, e := counters.ReadCounters(ctx, group)
		if e != nil {
			return e
		}

		before[group] = v
	}

	return nil
}

func (b Batch) measureWindow(
	ctx context.Context,
	counters CounterReader,
	first Workload,
	groups []string,
	baselines batchBaselines,
	report *BatchReport,
) error {
	start := time.Now()

	if err := b.Backend.Release(ctx, first.ProbeBarrier); err != nil {
		return err
	}

	if counters != nil {
		if err := waitBatchWindow(ctx, first.Duration); err != nil {
			return err
		}

		if err := b.collectCounterDeltas(ctx, counters, groups, baselines, report, start); err != nil {
			return err
		}

		if err := b.verifyMeasuredMode(ctx, report); err != nil {
			return err
		}
	}

	return nil
}

func waitBatchWindow(ctx context.Context, duration float64) error {
	window := time.NewTimer(time.Duration(duration * float64(time.Second)))
	select {
	case <-ctx.Done():
		window.Stop()
		return ctx.Err()
	case <-window.C:
	}

	return nil
}

func (b Batch) collectCounterDeltas(
	ctx context.Context,
	counters CounterReader,
	groups []string,
	baselines batchBaselines,
	report *BatchReport,
	start time.Time,
) error {
	if err := applySchedulerDelta(ctx, baselines, report); err != nil {
		return err
	}

	deltas, err := readGroupDeltas(ctx, counters, groups, baselines.before)
	if err != nil {
		return err
	}

	report.GroupCounters = deltas
	report.Elapsed = time.Since(start)

	report.Counters = report.GroupCounters[b.Cell.Group]
	if len(b.Cell.Configs) > 0 {
		return verifyGroupConfigs(ctx, counters, b.Cell.Configs)
	}

	return nil
}

func applySchedulerDelta(ctx context.Context, baselines batchBaselines, report *BatchReport) error {
	if baselines.schedulerBefore == nil {
		return nil
	}

	after, err := baselines.schedulerProcess.SchedulerCounters(ctx)
	if err != nil {
		return err
	}

	delta, err := SchedulerDelta(*baselines.schedulerBefore, after)
	if err != nil {
		return err
	}

	report.Scheduler = &delta

	return nil
}

func readGroupDeltas(
	ctx context.Context,
	counters CounterReader,
	groups []string,
	before map[string]tuning.CPUStat,
) (map[string]tuning.CPUStat, error) {
	deltas := map[string]tuning.CPUStat{}

	for _, group := range groups {
		after, err := counters.ReadCounters(ctx, group)
		if err != nil {
			return nil, err
		}

		delta, err := tuning.CPUStatDelta(before[group], after)
		if err != nil {
			return nil, err
		}

		deltas[group] = delta
	}

	return deltas, nil
}

func verifyGroupConfigs(ctx context.Context, counters CounterReader, configs map[string]tuning.GroupConfig) error {
	reader := counters.(ConfigReader)
	for name, want := range configs {
		got, err := reader.ReadConfig(ctx, name)
		if err != nil {
			return err
		}

		if got != want {
			return fmt.Errorf("group %s configuration drifted", name)
		}
	}

	return nil
}

func (b Batch) verifyMeasuredMode(ctx context.Context, report *BatchReport) error {
	if err := b.verifyModeState(ctx); err != nil {
		return err
	}

	if b.Cell.Governor != nil || b.Cell.RequireGovernorUnloaded {
		return b.verifyGovernorState(ctx, report)
	}

	return nil
}

func (b Batch) verifyModeState(ctx context.Context) error {
	mode, err := b.Cell.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Mode})
	if err != nil {
		return err
	}

	if err = b.Cell.Session.Owner.Match(mode.Owner); err != nil || mode.BootID != b.Cell.Session.BootID {
		return errors.New("mode identity drifted")
	}

	var actualMode string
	if json.Unmarshal(mode.Value, &actualMode) != nil || actualMode != b.Cell.Mode {
		return errors.New("mode drifted during measurement")
	}

	return nil
}

func (b Batch) verifyGovernorState(ctx context.Context, report *BatchReport) error {
	obs, err := b.Cell.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Governor})
	if err != nil {
		return err
	}

	if err = b.Cell.Session.Owner.Match(obs.Owner); err != nil || obs.BootID != b.Cell.Session.BootID {
		return errors.New("governor identity drifted")
	}

	var current tuning.GovernorConfig
	if json.Unmarshal(obs.Value, &current) != nil {
		return errors.New("invalid governor observation")
	}

	if b.Cell.RequireGovernorUnloaded && current.Loaded {
		return errors.New("governor loaded during measurement")
	}

	if b.Cell.Governor != nil && current != *b.Cell.Governor {
		return errors.New("governor drifted during measurement")
	}

	report.Governor = &current

	return nil
}

func (b Batch) waitWorkloads(
	ctx context.Context,
	procs []Process,
	workloadGroups []string,
	first Workload,
	report *BatchReport,
) error {
	for i, p := range procs {
		raw, e := p.Wait(ctx)
		if e != nil {
			return fmt.Errorf("workload %d: %w", i, e)
		}

		row, e := Collect(map[string]any{"elapsed_s": first.Duration}, b.Workloads[i].Kind, raw)
		if e != nil {
			return fmt.Errorf("collect workload %d: %w", i, e)
		}

		row["group"] = workloadGroups[i]
		report.Rows = append(report.Rows, row)
	}

	return nil
}
