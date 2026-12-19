package worker

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// SchedulerCounters contains the per-process migration counters observed in
// one fenced measurement. A missing field is an error, not a zero.
type SchedulerCounters struct{ Migrations, NonPreferred uint64 }

func ParseSchedulerCounters(r io.Reader) (SchedulerCounters, error) {
	var out SchedulerCounters

	seen := map[string]bool{}
	s := bufio.NewScanner(io.LimitReader(r, 1<<20+1))
	s.Buffer(make([]byte, 4096), 1<<20)

	total := 0

	for s.Scan() {
		line := s.Text()

		total += len(line) + 1
		if total > 1<<20 {
			return out, errors.New("scheduler observation too large")
		}

		key, val, ok := strings.Cut(line, ":")

		key = strings.TrimSpace(key)
		if isUnrecognizedSchedulerCounter(key, ok) {
			continue
		}

		if seen[key] {
			return out, fmt.Errorf("duplicate scheduler counter %s", key)
		}

		seen[key] = true

		v, err := strconv.ParseUint(strings.TrimSpace(val), 10, 64)
		if err != nil {
			return out, fmt.Errorf("invalid scheduler counter %s", key)
		}

		if key == "se.nr_migrations" {
			out.Migrations = v
		} else {
			out.NonPreferred = v
		}
	}

	if err := s.Err(); err != nil {
		return out, err
	}

	if !seen["se.nr_migrations"] || !seen["nr_migrations_cpu_non_preferred"] {
		return out, errors.New("required scheduler counter missing")
	}

	return out, nil
}

func isUnrecognizedSchedulerCounter(key string, ok bool) bool {
	return !ok || (key != "se.nr_migrations" && key != "nr_migrations_cpu_non_preferred")
}

func SchedulerDelta(before, after SchedulerCounters) (SchedulerCounters, error) {
	if after.Migrations < before.Migrations || after.NonPreferred < before.NonPreferred {
		return SchedulerCounters{}, errors.New("scheduler counter reset")
	}

	return SchedulerCounters{after.Migrations - before.Migrations, after.NonPreferred - before.NonPreferred}, nil
}
