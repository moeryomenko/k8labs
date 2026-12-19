// Package cgroupstats reduces recorded cgroup v2 CPU counters.
package cgroupstats

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

func counterFields() [4]string {
	return [4]string{"usage_usec", "nr_periods", "nr_throttled", "throttled_usec"}
}

// Sum combines complete per-container counters and detects overflow.
func Sum(stats map[string]map[string]uint64) (map[string]uint64, error) {
	out := map[string]uint64{}

	for _, key := range counterFields() {
		for _, values := range stats {
			v, ok := values[key]
			if !ok || math.MaxUint64-out[key] < v {
				return nil, fmt.Errorf("invalid aggregate counter %s", key)
			}

			out[key] += v
		}
	}

	return out, nil
}

// Parse reads bounded snapshots and rejects malformed or duplicated required counters.
func Parse(r io.Reader) (map[string]uint64, error) {
	data, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 1<<20 {
		return nil, fmt.Errorf("snapshot too large")
	}

	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 1024), 1<<20)

	out := map[string]uint64{}
	if err := scanStats(s, out); err != nil {
		return nil, err
	}

	for _, key := range counterFields() {
		if _, ok := out[key]; !ok {
			return nil, fmt.Errorf("missing counter %s", key)
		}
	}

	return out, nil
}

func scanStats(s *bufio.Scanner, out map[string]uint64) error {
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) == 0 {
			continue
		}

		wanted := false

		for _, key := range counterFields() {
			if key == f[0] {
				wanted = true
				break
			}
		}

		if !wanted {
			continue
		}

		if len(f) != 2 {
			return fmt.Errorf("malformed counter %s", f[0])
		}

		if _, ok := out[f[0]]; ok {
			return fmt.Errorf("duplicate counter %s", f[0])
		}

		v, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return fmt.Errorf("invalid counter %s", f[0])
		}

		out[f[0]] = v
	}

	if err := s.Err(); err != nil {
		return err
	}

	return nil
}

// Delta checks monotonic counters for one cgroup and computes its throttled ratio.
func Delta(before, after map[string]uint64) (map[string]any, error) {
	out := map[string]any{}

	for _, key := range counterFields() {
		b, bok := before[key]

		a, aok := after[key]
		if !bok || !aok {
			return nil, fmt.Errorf("missing counter %s", key)
		}

		if a < b {
			return nil, fmt.Errorf("counter regressed: %s", key)
		}

		out[key] = a - b
	}

	periods := out["nr_periods"].(uint64)
	throttled := out["nr_throttled"].(uint64)

	if periods == 0 {
		return nil, fmt.Errorf("no quota periods observed")
	}

	if throttled > periods {
		return nil, fmt.Errorf("throttled periods exceed total periods")
	}

	out["throttled_period_ratio"] = float64(throttled) / float64(periods)

	return out, nil
}
