package worker

import (
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"strings"
)

// Workload describes an allowlisted historical C workload. This only formats
// an argument vector; the caller must pin the binary and own all destinations.
type Workload struct {
	Kind, Group, Binary, Output, LoadBarrier, ProbeBarrier    string
	Threads, IntervalUS, PeriodUS, BurnUS, Rate, WorkUS, CPUs int
	Duration, Warmup                                          float64
}

// Command returns a deterministic argument vector without starting a process.
func (w Workload) Command() ([]string, error) {
	if err := validateWorkloadPathsAndTiming(w); err != nil {
		return nil, err
	}
	integer := strconv.Itoa
	formatReal := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	var args []string
	switch w.Kind {
	case fieldCpu:
		if w.Threads < 1 {
			return nil, errors.New("invalid CPU threads")
		}
		args = []string{
			valueThreads,
			integer(w.Threads),
			durationFlag,
			formatReal(w.Warmup + w.Duration + .5),
			waitFileFlag,
			w.LoadBarrier,
		}
	case workloadWakeup:
		if w.IntervalUS < 1 {
			return nil, errors.New("invalid wakeup interval")
		}
		args = []string{
			durationFlag,
			formatReal(w.Duration),
			"--interval-us",
			integer(w.IntervalUS),
			waitFileFlag,
			w.ProbeBarrier,
		}
	case modePeriodic:
		if w.Threads < 1 || w.PeriodUS < 1 || w.BurnUS < 1 || w.BurnUS > w.PeriodUS {
			return nil, errors.New("invalid periodic workload")
		}
		args = []string{
			valueThreads,
			integer(w.Threads),
			"--period-us",
			integer(w.PeriodUS),
			burnUsFlag,
			integer(w.BurnUS),
			durationFlag,
			formatReal(w.Duration),
			waitFileFlag,
			w.ProbeBarrier,
		}
	case workloadChurn:
		if w.Rate < 1 || w.WorkUS < 1 {
			return nil, errors.New("invalid churn workload")
		}
		args = []string{
			"--rate",
			integer(w.Rate),
			durationFlag,
			formatReal(w.Duration),
			"--work-us",
			integer(w.WorkUS),
			waitFileFlag,
			w.ProbeBarrier,
		}
	case workloadPingpong:
		if w.BurnUS < 0 {
			return nil, errors.New("invalid pingpong burn")
		}
		pin := "0"
		if w.CPUs >= 2 {
			pin = "1"
		}
		args = []string{
			durationFlag,
			formatReal(w.Duration),
			burnUsFlag,
			integer(w.BurnUS),
			"--pin",
			pin,
			"--pin-cpu",
			"1",
			waitFileFlag,
			w.ProbeBarrier,
		}
	default:
		return nil, errors.New("unsupported workload")
	}
	base := make([]string, 0, 3+len(args))
	base = append(base, w.Binary)
	return append(append(base, args...), "--output", w.Output), nil
}

func validateWorkloadPathsAndTiming(w Workload) error {
	for _, p := range []string{w.Binary, w.Output, w.LoadBarrier, w.ProbeBarrier} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
			return errors.New("workload paths must be canonical absolute paths")
		}
	}
	if invalidWorkloadTimingOrCPU(w) {
		return errors.New("invalid workload timing or CPU count")
	}
	return nil
}

func invalidWorkloadTimingOrCPU(w Workload) bool {
	return w.Duration <= 0 || w.Warmup < 0 || w.Duration > 3600 || w.Warmup > 3600 || w.Duration+w.Warmup > 3600 ||
		math.IsNaN(w.Duration) ||
		math.IsNaN(w.Warmup) ||
		math.IsInf(w.Duration, 0) ||
		math.IsInf(w.Warmup, 0) ||
		w.CPUs < 1
}
