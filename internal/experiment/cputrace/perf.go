package cputrace

import (
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

var (
	durationPattern = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*(ns|us|µs|ms|s)?\s*$`)
	durationToken   = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(ns|us|µs|ms|s)\b`)
	pidPattern      = regexp.MustCompile(`(?:^|[/:])(\d+)(?:\b|$)`)
)

func durationNS(s string) (uint64, error) {
	m := durationPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, errors.New("invalid duration")
	}

	multipliers := map[string]int64{"ns": 1, "us": 1000, "µs": 1000, "ms": 1000000, "s": 1000000000, "": 1000000}

	v, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return 0, errors.New("invalid duration")
	}

	v.Mul(v, new(big.Rat).SetInt64(multipliers[m[2]]))

	integer := new(big.Int).Quo(v.Num(), v.Denom())
	if !integer.IsUint64() {
		return 0, errors.New("duration overflow")
	}

	return integer.Uint64(), nil
}

type PerfLatency struct {
	PID      uint64 `json:"pid"`
	Runtime  uint64 `json:"runtime_ns"`
	Switches uint64 `json:"switches"`
	Average  uint64 `json:"average_delay_ns"`
	Maximum  uint64 `json:"maximum_delay_ns"`
}
type PerfTimehist struct {
	PID   uint64 `json:"pid"`
	Wait  uint64 `json:"wait_ns"`
	Delay uint64 `json:"sched_delay_ns"`
	Run   uint64 `json:"run_time_ns"`
}

// PerfLatencyRows parses selected PID rows; other and non-data lines are ignored.
// Output remains unqualified because row matching does not prove PID continuity.
func PerfLatencyRows(text string, targets map[uint64]bool) ([]PerfLatency, error) {
	if len(text) > 16<<20 {
		return nil, errors.New("perf output too large")
	}

	return parsePerfLatencyRows(text, targets)
}

func parsePerfLatencyRows(text string, targets map[uint64]bool) ([]PerfLatency, error) {
	rows := []PerfLatency{}

	for _, line := range strings.Split(text, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 5 {
			continue
		}

		m := pidPattern.FindStringSubmatch(fields[0])
		if m == nil {
			continue
		}

		pid, e := strconv.ParseUint(m[1], 10, 64)
		if e != nil {
			return nil, e
		}

		if !targets[pid] {
			continue
		}

		runtime, e := durationNS(fields[1])
		if e != nil {
			return nil, e
		}

		switches, e := strconv.ParseUint(strings.TrimSpace(fields[2]), 10, 64)
		if e != nil {
			return nil, e
		}

		avg, e := durationNS(fields[3])
		if e != nil {
			return nil, e
		}

		maximum, e := durationNS(fields[4])
		if e != nil {
			return nil, e
		}

		rows = append(rows, PerfLatency{pid, runtime, switches, avg, maximum})
	}

	return rows, nil
}

// PerfTimehistRows parses wait, scheduler delay and runtime for selected PIDs.
func PerfTimehistRows(text string, targets map[uint64]bool) ([]PerfTimehist, error) {
	if len(text) > 16<<20 {
		return nil, errors.New("perf output too large")
	}

	rows := []PerfTimehist{}

	for _, line := range strings.Split(text, "\n") {
		matches := pidPattern.FindAllStringSubmatchIndex(line, -1)
		if len(matches) == 0 {
			continue
		}

		m := matches[len(matches)-1]

		pid, e := strconv.ParseUint(line[m[2]:m[3]], 10, 64)
		if e != nil {
			return nil, e
		}

		if !targets[pid] {
			continue
		}

		durations := durationToken.FindAllString(line[m[1]:], -1)
		if len(durations) < 3 {
			return nil, errors.New("target timehist row lacks durations")
		}

		v := [3]uint64{}
		for i, raw := range durations[len(durations)-3:] {
			v[i], e = durationNS(raw)
			if e != nil {
				return nil, e
			}
		}

		rows = append(rows, PerfTimehist{pid, v[0], v[1], v[2]})
	}

	return rows, nil
}
