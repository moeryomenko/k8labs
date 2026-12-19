// Package collector parses and reduces captured Linux scheduler observations.
// It performs no host I/O; callers must preserve the raw input and provenance.
package collector

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// CPUTimes are Linux /proc/stat ticks, not microseconds.
type (
	CPUTimes struct{ Total, Idle, Steal uint64 }
	ProcStat struct {
		Aggregate       CPUTimes
		CPUs            map[int]CPUTimes
		ContextSwitches uint64
	}
)

type CPUPercent struct {
	CPU      int
	StealPct float64
}
type StatDelta struct {
	TotalTicks, IdleTicks, StealTicks, ContextSwitches uint64
	StealPctTotal, StealPctBusy, StealPctMaxCPU        float64
	PerCPU                                             []CPUPercent
}

// ParseProcStat requires aggregate, per-CPU, and context-switch counters.
func ParseProcStat(r io.Reader) (ProcStat, error) {
	parser := procStatParser{out: ProcStat{CPUs: map[int]CPUTimes{}}}

	data, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil {
		return ProcStat{}, err
	}

	if len(data) > 1<<20 {
		return ProcStat{}, errors.New("proc stat too large")
	}

	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 1024), 1<<20)

	for s.Scan() {
		if err := parser.parseLine(strings.Fields(s.Text())); err != nil {
			return ProcStat{}, err
		}
	}

	if err := s.Err(); err != nil {
		return ProcStat{}, err
	}

	if !parser.aggregate || !parser.ctxt || len(parser.out.CPUs) == 0 {
		return ProcStat{}, errors.New("incomplete proc stat")
	}

	return parser.out, nil
}

type procStatParser struct {
	out       ProcStat
	aggregate bool
	ctxt      bool
}

func (p *procStatParser) parseLine(fields []string) error {
	if len(fields) == 0 {
		return nil
	}

	key := fields[0]
	if key == "ctxt" {
		return p.parseCtxt(fields)
	}

	if key != fieldCpu && !strings.HasPrefix(key, fieldCpu) {
		return nil
	}

	return p.parseCPU(fields)
}

func (p *procStatParser) parseCtxt(fields []string) error {
	if p.ctxt || len(fields) != 2 {
		return errors.New("invalid ctxt")
	}

	v, e := strconv.ParseUint(fields[1], 10, 64)
	if e != nil {
		return e
	}

	p.out.ContextSwitches = v
	p.ctxt = true

	return nil
}

func (p *procStatParser) parseCPU(fields []string) error {
	key := fields[0]
	id := -1

	if key != fieldCpu {
		n, e := strconv.Atoi(strings.TrimPrefix(key, fieldCpu))
		if e != nil || n < 0 {
			return nil
		}

		id = n
		if _, ok := p.out.CPUs[id]; ok {
			return errors.New("duplicate CPU")
		}
	} else if p.aggregate {
		return errors.New("duplicate aggregate CPU")
	}

	v, vErr := parseCPUTimes(fields)
	if vErr != nil {
		return vErr
	}

	if id < 0 {
		p.out.Aggregate = v
		p.aggregate = true
	} else {
		p.out.CPUs[id] = v
	}

	return nil
}

func parseCPUTimes(fields []string) (CPUTimes, error) {
	if len(fields) < 9 {
		return CPUTimes{}, errors.New("missing CPU counters")
	}

	var (
		vals [8]uint64
		sum  uint64
	)

	for i := range vals {
		v, e := strconv.ParseUint(fields[i+1], 10, 64)
		if e != nil || math.MaxUint64-sum < v {
			return CPUTimes{}, errors.New("invalid CPU counter")
		}

		vals[i] = v
		sum += v
	}

	v := CPUTimes{Total: sum, Idle: vals[3] + vals[4], Steal: vals[7]}

	return v, nil
}

func cpuDelta(b, a CPUTimes) (CPUTimes, error) {
	if a.Total < b.Total || a.Idle < b.Idle || a.Steal < b.Steal {
		return CPUTimes{}, errors.New("CPU counter reset")
	}

	d := CPUTimes{a.Total - b.Total, a.Idle - b.Idle, a.Steal - b.Steal}
	if d.Idle > d.Total || d.Steal > d.Total-d.Idle {
		return CPUTimes{}, errors.New("inconsistent CPU counters")
	}

	return d, nil
}

// ReduceProcStat rejects resets and CPU hotplug rather than silently clamping.
func ReduceProcStat(b, a ProcStat) (StatDelta, error) {
	var out StatDelta

	d, e := cpuDelta(b.Aggregate, a.Aggregate)
	if e != nil {
		return out, e
	}

	if len(b.CPUs) == 0 || len(b.CPUs) != len(a.CPUs) || a.ContextSwitches < b.ContextSwitches {
		return out, errors.New("CPU set changed or context switches reset")
	}

	if d.Total == 0 || d.Total == d.Idle {
		return out, errors.New("zero total or busy ticks")
	}

	out.TotalTicks, out.IdleTicks, out.StealTicks, out.ContextSwitches = d.Total, d.Idle, d.Steal, a.ContextSwitches-b.ContextSwitches
	out.StealPctTotal = 100 * float64(d.Steal) / float64(d.Total)
	out.StealPctBusy = 100 * float64(d.Steal) / float64(d.Total-d.Idle)

	return deriveTickDeltas(b, a, out)
}

func deriveTickDeltas(b, a ProcStat, out StatDelta) (StatDelta, error) {
	ids := make([]int, 0, len(b.CPUs))
	for id := range b.CPUs {
		ids = append(ids, id)
	}

	sort.Ints(ids)

	for _, id := range ids {
		after, ok := a.CPUs[id]
		if !ok {
			return StatDelta{}, errors.New("CPU set changed")
		}

		delta, e := cpuDelta(b.CPUs[id], after)
		if e != nil || delta.Total == 0 {
			return StatDelta{}, fmt.Errorf("invalid CPU %d delta", id)
		}

		pct := 100 * float64(delta.Steal) / float64(delta.Total)

		out.PerCPU = append(out.PerCPU, CPUPercent{id, pct})
		if pct > out.StealPctMaxCPU {
			out.StealPctMaxCPU = pct
		}
	}

	return out, nil
}
