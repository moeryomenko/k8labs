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

	args, err := w.commandArguments()
	if err != nil {
		return nil, err
	}

	base := make([]string, 0, 3+len(args))
	base = append(base, w.Binary)

	return append(append(base, args...), "--output", w.Output), nil
}

func (w Workload) commandArguments() ([]string, error) {
	switch w.Kind {
	case fieldCpu:
		return w.cpuArguments()
	case workloadWakeup:
		return w.wakeupArguments()
	case modePeriodic:
		return w.periodicArguments()
	case workloadChurn:
		return w.churnArguments()
	case workloadPingpong:
		return w.pingpongArguments()
	default:
		return nil, errors.New("unsupported workload")
	}
}

func formatArgumentFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func (w Workload) cpuArguments() ([]string, error) {
	if w.Threads < 1 {
		return nil, errors.New("invalid CPU threads")
	}

	return []string{
		valueThreads,
		strconv.Itoa(w.Threads),
		durationFlag,
		formatArgumentFloat(w.Warmup + w.Duration + .5),
		waitFileFlag,
		w.LoadBarrier,
	}, nil
}

func (w Workload) wakeupArguments() ([]string, error) {
	if w.IntervalUS < 1 {
		return nil, errors.New("invalid wakeup interval")
	}

	return []string{
		durationFlag,
		formatArgumentFloat(w.Duration),
		"--interval-us",
		strconv.Itoa(w.IntervalUS),
		waitFileFlag,
		w.ProbeBarrier,
	}, nil
}

func (w Workload) periodicArguments() ([]string, error) {
	if w.Threads < 1 || w.PeriodUS < 1 || w.BurnUS < 1 || w.BurnUS > w.PeriodUS {
		return nil, errors.New("invalid periodic workload")
	}

	return []string{
		valueThreads,
		strconv.Itoa(w.Threads),
		"--period-us",
		strconv.Itoa(w.PeriodUS),
		burnUsFlag,
		strconv.Itoa(w.BurnUS),
		durationFlag,
		formatArgumentFloat(w.Duration),
		waitFileFlag,
		w.ProbeBarrier,
	}, nil
}

func (w Workload) churnArguments() ([]string, error) {
	if w.Rate < 1 || w.WorkUS < 1 {
		return nil, errors.New("invalid churn workload")
	}

	return []string{
		"--rate",
		strconv.Itoa(w.Rate),
		durationFlag,
		formatArgumentFloat(w.Duration),
		"--work-us",
		strconv.Itoa(w.WorkUS),
		waitFileFlag,
		w.ProbeBarrier,
	}, nil
}

func (w Workload) pingpongArguments() ([]string, error) {
	if w.BurnUS < 0 {
		return nil, errors.New("invalid pingpong burn")
	}

	pin := "0"
	if w.CPUs >= 2 {
		pin = "1"
	}

	return []string{
		durationFlag,
		formatArgumentFloat(w.Duration),
		burnUsFlag,
		strconv.Itoa(w.BurnUS),
		"--pin",
		pin,
		"--pin-cpu",
		"1",
		waitFileFlag,
		w.ProbeBarrier,
	}, nil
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
