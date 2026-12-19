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

func (b Batch) execute(ctx context.Context, counters CounterReader) (report BatchReport, err error) {
	if !nilValue(b.Observer) && nilValue(counters) {
		return report, errors.New("observer requires measured counter window")
	}
	if nilValue(b.Backend) || len(b.Workloads) == 0 || len(b.Workloads) > 32 {
		return report, errors.New("invalid workload batch")
	}
	if len(b.Cell.Configs) > 0 {
		if _, ok := counters.(ConfigReader); !ok {
			return report, errors.New("configured groups require readback")
		}
	}
	first := b.Workloads[0]
	if first.LoadBarrier == first.ProbeBarrier {
		return report, errors.New("batch barriers must be distinct")
	}
	commands := make([][]string, 0, len(b.Workloads))
	groups := b.Cell.Groups
	if len(groups) == 0 {
		groups = []string{b.Cell.Group}
	}
	allowed := map[string]bool{}
	for _, g := range groups {
		allowed[g] = true
	}
	workloadGroups := make([]string, 0, len(b.Workloads))
	outputs := map[string]bool{}
	for i := range b.Workloads {
		w := &b.Workloads[i]
		if !b.Backend.Allows(w.Kind) {
			return report, errors.New("workload unsupported by backend")
		}
		group := w.Group
		if group == "" {
			group = b.Cell.Group
		}
		if !allowed[group] {
			return report, errors.New("workload group is not owned")
		}
		workloadGroups = append(workloadGroups, group)
		if w.LoadBarrier != first.LoadBarrier || w.ProbeBarrier != first.ProbeBarrier || w.Warmup != first.Warmup ||
			w.Duration != first.Duration {
			return report, errors.New("inconsistent batch timing or barriers")
		}
		if outputs[w.Output] || w.Output == w.LoadBarrier || w.Output == w.ProbeBarrier {
			return report, errors.New("duplicate or reserved workload output")
		}
		outputs[w.Output] = true
		cmd, e := w.Command()
		if e != nil {
			return report, e
		}
		commands = append(commands, cmd)
	}
	err = b.Cell.Run(ctx, func(ctx context.Context, _ string) (dispatchErr error) {
		var procs []Process
		observerStarted := false
		defer func() {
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
		}()
		for i, cmd := range commands {
			p, e := b.Backend.Start(ctx, workloadGroups[i], b.Workloads[i].Kind, cmd)
			if e != nil {
				return fmt.Errorf("start workload %d: %w", i, e)
			}
			if nilValue(p) {
				return errors.New("backend returned no process")
			}
			procs = append(procs, p)
		}
		if e := b.Backend.Release(ctx, first.LoadBarrier); e != nil {
			return e
		}
		timer := time.NewTimer(time.Duration(first.Warmup * float64(time.Second)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if !nilValue(b.Observer) {
			if e := b.Observer.Start(ctx); e != nil {
				return e
			}
			observerStarted = true
		}
		before := map[string]tuning.CPUStat{}
		var schedulerBefore *SchedulerCounters
		var schedulerProcess SchedulerCounterProcess
		for i := range b.Workloads {
			workload := &b.Workloads[i]
			if workload.Kind != workloadPingpong || counters == nil {
				continue
			}
			if schedulerProcess != nil {
				return errors.New("multiple pingpong processes")
			}
			var ok bool
			schedulerProcess, ok = procs[i].(SchedulerCounterProcess)
			if !ok {
				return errors.New("missing fenced scheduler counter reader")
			}
			v, e := schedulerProcess.SchedulerCounters(ctx)
			if e != nil {
				return e
			}
			schedulerBefore = &v
		}
		if counters != nil {
			for _, group := range groups {
				v, e := counters.ReadCounters(ctx, group)
				if e != nil {
					return e
				}
				before[group] = v
			}
		}
		start := time.Now()
		if e := b.Backend.Release(ctx, first.ProbeBarrier); e != nil {
			return e
		}
		if counters != nil {
			window := time.NewTimer(time.Duration(first.Duration * float64(time.Second)))
			select {
			case <-ctx.Done():
				window.Stop()
				return ctx.Err()
			case <-window.C:
			}
			if schedulerBefore != nil {
				after, e := schedulerProcess.SchedulerCounters(ctx)
				if e != nil {
					return e
				}
				delta, e := SchedulerDelta(*schedulerBefore, after)
				if e != nil {
					return e
				}
				report.Scheduler = &delta
			}
			report.GroupCounters = map[string]tuning.CPUStat{}
			for _, group := range groups {
				after, e := counters.ReadCounters(ctx, group)
				if e != nil {
					return e
				}
				delta, e := tuning.CPUStatDelta(before[group], after)
				if e != nil {
					return e
				}
				report.GroupCounters[group] = delta
			}
			report.Elapsed = time.Since(start)
			report.Counters = report.GroupCounters[b.Cell.Group]
			if len(b.Cell.Configs) > 0 {
				reader := counters.(ConfigReader)
				for name, want := range b.Cell.Configs {
					got, e := reader.ReadConfig(ctx, name)
					if e != nil {
						return e
					}
					if got != want {
						return fmt.Errorf("group %s configuration drifted", name)
					}
				}
			}
			mode, e := b.Cell.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Mode})
			if e != nil {
				return e
			}
			if e = b.Cell.Session.Owner.Match(mode.Owner); e != nil || mode.BootID != b.Cell.Session.BootID {
				return errors.New("mode identity drifted")
			}
			var actualMode string
			if json.Unmarshal(mode.Value, &actualMode) != nil || actualMode != b.Cell.Mode {
				return errors.New("mode drifted during measurement")
			}
			if b.Cell.Governor != nil || b.Cell.RequireGovernorUnloaded {
				obs, e := b.Cell.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Governor})
				if e != nil {
					return e
				}
				if e = b.Cell.Session.Owner.Match(obs.Owner); e != nil || obs.BootID != b.Cell.Session.BootID {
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
			}
		}
		if observerStarted {
			system, e := b.Observer.Stop(ctx)
			if e != nil {
				return e
			}
			report.System = system
			observerStarted = false
		}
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
	})
	if err != nil {
		return BatchReport{}, err
	}
	return report, nil
}
