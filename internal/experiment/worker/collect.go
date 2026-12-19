package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

// Collect merges one bounded workload JSON observation into a copy of the
// caller's row. Invalid numeric fields fail closed instead of fabricating data.
func Collect(row map[string]any, kind string, raw []byte) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > 1<<20 {
		return nil, errors.New("invalid workload output size")
	}

	var data map[string]json.RawMessage

	d := json.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(&data); err != nil {
		return nil, err
	}

	if data == nil {
		return nil, errors.New("workload output must be an object")
	}

	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("extra or invalid workload data")
	}

	out := make(map[string]any, len(row)+len(data))
	for k, v := range row {
		out[k] = v
	}

	number := func(key string) (float64, error) {
		return readNumericMetric(data, key)
	}
	integer := func(key string) (int64, error) {
		n, e := number(key)
		if e != nil {
			return 0, e
		}

		if n != math.Trunc(n) || n > float64(1<<53) {
			return 0, fmt.Errorf("invalid integer %s", key)
		}

		return int64(n), nil
	}

	return collectWorkloadMetrics(row, kind, data, out, number, integer)
}

func readNumericMetric(data map[string]json.RawMessage, key string) (float64, error) {
	v, ok := data[key]
	if !ok {
		return 0, nil
	}

	var n float64
	if json.Unmarshal(v, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0, fmt.Errorf("invalid %s", key)
	}

	return n, nil
}

func collectWorkloadMetrics(
	row map[string]any,
	kind string,
	data map[string]json.RawMessage,
	out map[string]any,
	number func(key string) (float64, error),
	integer func(key string) (int64, error),
) (map[string]any, error) {
	copyNumbers := func(keys ...string) error {
		return collectOptionalNumbers(data, out, number, keys)
	}

	switch kind {
	case fieldCpu:
		if err := collectIterationMetrics(row, out, integer); err != nil {
			return nil, err
		}
	case workloadWakeup, modePeriodic, workloadPingpong:
		if e := copyNumbers("samples", "round_trips", "p50_us", "p99_us", "p999_us", "max_us"); e != nil {
			return nil, e
		}

		if kind == modePeriodic {
			if err := collectPeriodicMetrics(data, out, number, integer); err != nil {
				return nil, err
			}
		}

		if err := collectPingpongMetrics(kind, out, number, integer); err != nil {
			return nil, err
		}
	case workloadChurn:
		if e := copyNumbers("rate", "work_us", "created", "completed", "tasks_per_s", "p50_us", "p99_us", "p999_us", "max_us", "completion_p50_us", "completion_p99_us", "completion_p999_us", "completion_max_us"); e != nil {
			return nil, e
		}
	default:
		return nil, errors.New("unknown workload kind")
	}

	return out, nil
}

func collectPingpongMetrics(
	kind string,
	out map[string]any,
	number func(key string) (float64, error),
	integer func(key string) (int64, error),
) error {
	if kind == workloadPingpong {
		for _, k := range []string{"pinned", "failed", "burn_us"} {
			n, e := integer(k)
			if e != nil {
				return e
			}

			out[k] = n
		}

		n, e := number("round_trips_per_s")
		if e != nil {
			return e
		}

		out["round_trips_per_s"] = n
	}

	return nil
}

func collectOptionalNumbers(
	data map[string]json.RawMessage,
	out map[string]any,
	number func(key string) (float64, error),
	keys []string,
) error {
	for _, k := range keys {
		if _, ok := data[k]; !ok {
			continue
		}

		n, e := number(k)
		if e != nil {
			return e
		}

		out[k] = n
	}

	return nil
}

func collectIterationMetrics(row, out map[string]any, integer func(key string) (int64, error)) error {
	iterations, e := integer("iterations")
	if e != nil {
		return e
	}

	threads, e := integer("threads")
	if e != nil {
		return e
	}

	elapsed, ok := row["elapsed_s"].(float64)
	if !ok || elapsed <= 0 || math.IsNaN(elapsed) || math.IsInf(elapsed, 0) {
		return errors.New("invalid elapsed time")
	}

	out["iterations"] = iterations
	out["iterations_per_s"] = float64(iterations) / elapsed
	out["cpu_threads"] = threads

	return nil
}

func collectPeriodicMetrics(
	data map[string]json.RawMessage,
	out map[string]any,
	number func(key string) (float64, error),
	integer func(key string) (int64, error),
) error {
	for _, k := range []string{"iterations", "overruns", "missed_periods"} {
		n, e := integer(k)
		if e != nil {
			return e
		}

		out[k] = n
	}

	samples, e := integer("samples")
	if e != nil {
		return e
	}

	missed := out["missed_periods"].(int64)

	rate := 0.0
	if samples+missed > 0 {
		rate = 100 * float64(missed) / float64(samples+missed)
	}

	out["missed_period_rate_pct"] = rate

	cv, e := number("thread_cv")
	if e != nil {
		return e
	}

	out["thread_cv"] = cv

	var iters []int64
	if b, ok := data["thread_iters"]; ok {
		if json.Unmarshal(b, &iters) != nil {
			return errors.New("invalid thread iterations")
		}

		for _, n := range iters {
			if n < 0 {
				return errors.New("invalid thread iterations")
			}
		}
	} else {
		iters = []int64{}
	}

	out["thread_iters"] = iters

	return nil
}
