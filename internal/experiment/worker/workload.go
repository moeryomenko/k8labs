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
	for _, p := range []string{w.Binary, w.Output, w.LoadBarrier, w.ProbeBarrier} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
			return nil, errors.New("workload paths must be canonical absolute paths")
		}
	}
	if w.Duration <= 0 || w.Warmup < 0 || w.Duration > 3600 || w.Warmup > 3600 || w.Duration+w.Warmup > 3600 || math.IsNaN(w.Duration) || math.IsNaN(w.Warmup) || math.IsInf(w.Duration, 0) || math.IsInf(w.Warmup, 0) || w.CPUs < 1 {
		return nil, errors.New("invalid workload timing or CPU count")
	}
	integer := strconv.Itoa
	real := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	base := []string{w.Binary}
	var args []string
	switch w.Kind {
	case fieldCpu:
		if w.Threads < 1 {
			return nil, errors.New("invalid CPU threads")
		}
		args = []string{"--threads", integer(w.Threads), "--duration", real(w.Warmup + w.Duration + .5), "--wait-file", w.LoadBarrier}
	case workloadWakeup:
		if w.IntervalUS < 1 {
			return nil, errors.New("invalid wakeup interval")
		}
		args = []string{"--duration", real(w.Duration), "--interval-us", integer(w.IntervalUS), "--wait-file", w.ProbeBarrier}
	case modePeriodic:
		if w.Threads < 1 || w.PeriodUS < 1 || w.BurnUS < 1 || w.BurnUS > w.PeriodUS {
			return nil, errors.New("invalid periodic workload")
		}
		args = []string{"--threads", integer(w.Threads), "--period-us", integer(w.PeriodUS), "--burn-us", integer(w.BurnUS), "--duration", real(w.Duration), "--wait-file", w.ProbeBarrier}
	case workloadChurn:
		if w.Rate < 1 || w.WorkUS < 1 {
			return nil, errors.New("invalid churn workload")
		}
		args = []string{"--rate", integer(w.Rate), "--duration", real(w.Duration), "--work-us", integer(w.WorkUS), "--wait-file", w.ProbeBarrier}
	case workloadPingpong:
		if w.BurnUS < 0 {
			return nil, errors.New("invalid pingpong burn")
		}
		pin := "0"
		if w.CPUs >= 2 {
			pin = "1"
		}
		args = []string{"--duration", real(w.Duration), "--burn-us", integer(w.BurnUS), "--pin", pin, "--pin-cpu", "1", "--wait-file", w.ProbeBarrier}
	default:
		return nil, errors.New("unsupported workload")
	}
	return append(append(base, args...), "--output", w.Output), nil
}
