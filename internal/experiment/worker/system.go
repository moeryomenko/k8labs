package worker

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
)

type SystemSnapshot struct {
	Stat               collector.ProcStat
	Preferred          string
	PreferredSupported bool
	Pressure           float64
}

// SystemSource must freshly observe the fenced guest and verify its owner and
// boot identity on every read and honor context cancellation. No host source
// is selected automatically.
type SystemSource interface {
	Snapshot(context.Context) (SystemSnapshot, error)
}
type timedSnapshot struct {
	at    time.Time
	value SystemSnapshot
}
type SystemSampler struct {
	Source   SystemSource
	Interval time.Duration
	mu       sync.Mutex
	samples  []timedSnapshot
	err      error
	cancel   context.CancelFunc
	done     chan struct{}
	started  bool
}

func (s *SystemSampler) read(ctx context.Context) (timedSnapshot, error) {
	v, err := s.Source.Snapshot(ctx)
	if err != nil {
		return timedSnapshot{}, err
	}

	if math.IsNaN(v.Pressure) || math.IsInf(v.Pressure, 0) || v.Pressure < 0 {
		return timedSnapshot{}, errors.New("invalid pressure")
	}

	if !v.PreferredSupported && v.Preferred != "" {
		return timedSnapshot{}, errors.New("unsupported preferred mask has value")
	}

	if v.PreferredSupported {
		if _, err = ParseCPUList(v.Preferred); err != nil {
			return timedSnapshot{}, err
		}
	}

	cpus := make(map[int]collector.CPUTimes, len(v.Stat.CPUs))
	for id, value := range v.Stat.CPUs {
		cpus[id] = value
	}

	v.Stat.CPUs = cpus

	return timedSnapshot{at: time.Now(), value: v}, nil
}

func (s *SystemSampler) Start(ctx context.Context) error {
	first, firstErr := beginSampling(s, ctx)
	if firstErr != nil {
		return firstErr
	}

	sampleCtx, cancel := context.WithCancel(ctx)

	s.mu.Lock()
	s.samples = []timedSnapshot{first}
	s.err = nil
	s.cancel = cancel
	s.done = make(chan struct{})
	done := s.done
	s.mu.Unlock()

	go func() {
		defer close(done)

		ticker := time.NewTicker(s.Interval)
		defer ticker.Stop()

		for {
			select {
			case <-sampleCtx.Done():
				return
			case <-ticker.C:
				v, e := s.read(sampleCtx)
				if e != nil {
					if sampleCtx.Err() != nil {
						return
					}

					s.mu.Lock()
					s.err = e
					s.mu.Unlock()

					return
				}

				s.mu.Lock()
				s.samples = append(s.samples, v)
				s.mu.Unlock()
			}
		}
	}()

	return nil
}

func beginSampling(s *SystemSampler, ctx context.Context) (timedSnapshot, error) {
	if _, ok := ctx.Deadline(); !ok {
		return timedSnapshot{}, errors.New("sampler requires deadline")
	}

	if nilValue(s.Source) || s.Interval < 10*time.Millisecond || s.Interval > time.Second {
		return timedSnapshot{}, errors.New("invalid sampler")
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return timedSnapshot{}, errors.New("sampler already started")
	}

	s.started = true
	s.mu.Unlock()

	first, err := s.read(ctx)
	if err != nil {
		s.mu.Lock()
		s.started = false
		s.mu.Unlock()

		return timedSnapshot{}, err
	}

	return first, nil
}

func (s *SystemSampler) join(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.cancel == nil {
		s.mu.Unlock()
		return errors.New("sampler not started")
	}

	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	cancel()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func (s *SystemSampler) Abort(ctx context.Context) error {
	if err := s.join(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	s.started = false
	s.mu.Unlock()

	return nil
}

func (s *SystemSampler) Stop(ctx context.Context) (map[string]any, error) {
	if err := s.join(ctx); err != nil {
		return nil, err
	}

	last, err := s.read(ctx)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil {
		return nil, s.err
	}

	samples := append(append([]timedSnapshot(nil), s.samples...), last)
	if len(samples) < 2 {
		return nil, errors.New("insufficient system observations")
	}

	first := samples[0]
	if first.value.PreferredSupported != last.value.PreferredSupported {
		return nil, errors.New("preferred CPU support changed")
	}

	elapsed := last.at.Sub(first.at).Seconds()
	if elapsed <= 0 {
		return nil, errors.New("invalid sampler elapsed time")
	}

	delta, err := collector.ReduceProcStat(first.value.Stat, last.value.Stat)
	if err != nil {
		return nil, err
	}

	summary, err := summarizeSamples(samples)
	if err != nil {
		return nil, err
	}

	out := buildSystemSummary(
		len(samples),
		elapsed,
		delta,
		first,
		last,
		summary.transitions,
		summary.maxPressure,
		summary.minCount,
		summary.maxCount,
		summary.changes,
	)
	s.started = false

	return out, nil
}

type sampleSummary struct {
	transitions []map[string]any
	maxPressure float64
	minCount    int
	maxCount    int
	changes     int
}

func summarizeSamples(samples []timedSnapshot) (sampleSummary, error) {
	summary := sampleSummary{
		transitions: []map[string]any{},
		maxPressure: 0,
		minCount:    -1,
		maxCount:    -1,
		changes:     0,
	}

	previous := samples[0].value.Preferred
	for i, sample := range samples {
		if sample.value.PreferredSupported != samples[0].value.PreferredSupported {
			return sampleSummary{}, errors.New("preferred CPU support changed")
		}

		if sample.value.Pressure > summary.maxPressure {
			summary.maxPressure = sample.value.Pressure
		}

		if sample.value.PreferredSupported {
			cpus, e := ParseCPUList(sample.value.Preferred)
			if e != nil {
				return sampleSummary{}, e
			}

			n := len(cpus)

			summary.minCount, summary.maxCount = updatePreferredCounts(summary.minCount, summary.maxCount, n)
			if preferredChanged(i, sample.value.Preferred, previous) {
				summary.changes++
				summary.transitions = append(
					summary.transitions,
					map[string]any{
						"elapsed_s": sample.at.Sub(samples[0].at).Seconds(),
						"preferred": sample.value.Preferred,
						"count":     n,
					},
				)
			}

			previous = sample.value.Preferred
		}
	}

	return summary, nil
}

func updatePreferredCounts(minCount, maxCount, n int) (minResult, maxResult int) {
	if minCount < 0 || n < minCount {
		minCount = n
	}

	if n > maxCount {
		maxCount = n
	}

	return minCount, maxCount
}

func preferredChanged(index int, preferred, previous string) bool {
	return index > 0 && preferred != previous
}

func buildSystemSummary(
	sampleCount int,
	elapsed float64,
	delta collector.StatDelta,
	first, last timedSnapshot,
	transitions []map[string]any,
	maxPressure float64,
	minCount, maxCount, changes int,
) map[string]any {
	perCPU := make([]map[string]any, 0, len(delta.PerCPU))
	for _, v := range delta.PerCPU {
		perCPU = append(perCPU, map[string]any{fieldCpu: v.CPU, "steal_pct": v.StealPct})
	}

	out := map[string]any{
		"samples":               sampleCount,
		"sample_elapsed_s":      elapsed,
		"steal_pct_total":       delta.StealPctTotal,
		"steal_pct_busy":        delta.StealPctBusy,
		"steal_pct_max_cpu":     delta.StealPctMaxCPU,
		"ctxt":                  delta.ContextSwitches,
		"ctxt_per_s":            float64(delta.ContextSwitches) / elapsed,
		"per_cpu_steal":         perCPU,
		"psi_some_avg10_max":    maxPressure,
		"preferred_first":       first.value.Preferred,
		"preferred_last":        last.value.Preferred,
		"preferred_changes":     changes,
		"preferred_transitions": transitions,
	}
	if first.value.PreferredSupported {
		out["preferred_min"] = minCount
		out["preferred_max"] = maxCount
	} else {
		out["preferred_min"] = nil
		out["preferred_max"] = nil
	}

	return out
}
