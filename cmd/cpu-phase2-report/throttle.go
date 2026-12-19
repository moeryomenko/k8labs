package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type throttleSample struct {
	Timestamp string          `json:"timestamp"`
	CPUStat   string          `json:"cpu_stat"`
	CPUWeight json.RawMessage `json:"cpu_weight"`
	CPUMax    string          `json:"cpu_max"`
}
type throttleEvidence struct {
	Qualification string           `json:"qualification"`
	Name          string           `json:"workload_name"`
	Workload      string           `json:"workload_type"`
	QoS           string           `json:"qos_class"`
	Duration      float64          `json:"duration_seconds"`
	Samples       []throttleSample `json:"cgroup_samples"`
}
type throttleResult struct {
	Qualification         string
	Name, Workload, QoS   string
	Duration              float64
	Count                 int
	Events, Periods, Usec uint64
	Intervals             []throttleInterval
	CPUWeight             *int
	CPUMax                string
}
type throttleInterval struct {
	At           string
	Seconds      float64
	Events, Usec uint64
}

func readThrottleEvidence(path string) (throttleEvidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return throttleEvidence{}, err
	}

	var row throttleEvidence
	if err := json.Unmarshal(raw, &row); err != nil {
		return throttleEvidence{}, err
	}

	if row.Name == "" || row.Workload == "" || row.QoS == "" || row.Duration <= 0 ||
		!validQualification(row.Qualification) {
		return throttleEvidence{}, errors.New("invalid experiment identity or duration")
	}

	return row, nil
}

func parseThrottleTimestamp(timestamp string, index int, lastTime time.Time) (time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil || index > 0 && !at.After(lastTime) {
		return time.Time{}, errors.New("invalid sample timestamp order")
	}

	return at, nil
}

func validateThrottleStat(stat, last map[string]uint64, index int) error {
	for _, key := range []string{fieldNrPeriods, nrThrottledField, throttledUsecField} {
		if _, ok := stat[key]; !ok {
			return fmt.Errorf("missing counter %s", key)
		}

		if index > 0 && stat[key] < last[key] {
			return fmt.Errorf("counter reset: %s", key)
		}
	}

	return nil
}

func prepareThrottleSample(
	sample throttleSample,
	index int,
	last map[string]uint64,
	lastTime time.Time,
	result *throttleResult,
) (map[string]uint64, time.Time, error) {
	weight, err := parseWeight(sample.CPUWeight)
	if err != nil {
		return nil, time.Time{}, err
	}

	if index == 0 {
		result.CPUWeight = weight
	}

	at, err := parseThrottleTimestamp(sample.Timestamp, index, lastTime)
	if err != nil {
		return nil, time.Time{}, err
	}

	stat, err := parseCPUStat(strings.ReplaceAll(sample.CPUStat, `\n`, "\n"))
	if err != nil {
		return nil, time.Time{}, err
	}

	if err := validateThrottleStat(stat, last, index); err != nil {
		return nil, time.Time{}, err
	}

	if index > 0 {
		result.Intervals = append(result.Intervals, throttleInterval{
			At:      sample.Timestamp,
			Seconds: at.Sub(lastTime).Seconds(),
			Events:  stat[nrThrottledField] - last[nrThrottledField],
			Usec:    stat[throttledUsecField] - last[throttledUsecField],
		})
	}

	return stat, at, nil
}

func applyThrottleSamples(samples []throttleSample, result *throttleResult) error {
	result.CPUMax = samples[0].CPUMax

	var (
		first, last map[string]uint64
		lastTime    time.Time
	)
	for i, s := range samples {
		stat, at, err := prepareThrottleSample(s, i, last, lastTime, result)
		if err != nil {
			return err
		}

		if i == 0 {
			first = stat
		}

		last = stat
		lastTime = at
	}

	result.Events = last[nrThrottledField] - first[nrThrottledField]
	result.Periods = last[fieldNrPeriods] - first[fieldNrPeriods]

	result.Usec = last[throttledUsecField] - first[throttledUsecField]
	if result.Events > result.Periods {
		return errors.New("throttled periods exceed total")
	}

	return nil
}

func readThrottle(path string) (throttleResult, error) {
	row, err := readThrottleEvidence(path)
	if err != nil {
		return throttleResult{}, err
	}

	result := throttleResult{
		Name:          row.Name,
		Workload:      row.Workload,
		QoS:           row.QoS,
		Duration:      row.Duration,
		Count:         len(row.Samples),
		Qualification: row.Qualification,
	}
	if len(row.Samples) == 0 {
		return result, nil
	}

	if err := applyThrottleSamples(row.Samples, &result); err != nil {
		return throttleResult{}, err
	}

	return result, nil
}

func parseWeight(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	value := string(raw)
	if value != "" && value[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
	}

	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 10000 || strconv.Itoa(n) != value {
		return nil, errors.New("invalid cpu.weight")
	}

	return &n, nil
}

func throttleReport(dir string, out io.Writer) error {
	rows, rowsErr := loadThrottleResults(dir)
	if rowsErr != nil {
		return rowsErr
	}

	var b strings.Builder
	fmt.Fprintln(&b, "UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established.")
	writeThrottleRows(rows, &b)
	fmt.Fprintln(&b, "\nQoS Class Comparison")

	for i := range rows {
		r := &rows[i]
		if r.Count < 2 {
			fmt.Fprintf(&b, "%s %s: unavailable\n", r.Workload, r.QoS)
		} else {
			fmt.Fprintf(&b, "%s %s: %d events, %.2fs throttled\n", r.Workload, r.QoS, r.Events, float64(r.Usec)/1e6)
		}
	}

	n, e := io.WriteString(out, b.String())
	if e == nil && n != b.Len() {
		return io.ErrShortWrite
	}

	return e
}

func writeThrottleRows(rows []throttleResult, b *strings.Builder) {
	for i := range rows {
		r := &rows[i]
		fmt.Fprintf(b, "\nExperiment: %s\nType: %s, QoS: %s, Duration: %.1fs\n", r.Name, r.Workload, r.QoS, r.Duration)

		if r.Qualification != "" {
			fmt.Fprintf(b, "Input qualification: %s\n", r.Qualification)
		}

		if r.Count < 2 {
			fmt.Fprintln(b, "Cgroup samples: insufficient for deltas")
			continue
		}

		fmt.Fprintf(b, "Samples: %d\nThrottle events: %d\nThrottled time: %.1fms\n", r.Count, r.Events, float64(r.Usec)/1000)

		if r.CPUWeight != nil {
			fmt.Fprintf(b, "cpu.weight: %d\n", *r.CPUWeight)
		}

		if r.CPUMax != "" {
			fmt.Fprintf(b, "cpu.max: %s\n", r.CPUMax)
		}

		if r.Periods == 0 {
			fmt.Fprintln(b, "Throttle ratio: unavailable (no periods)")
		} else {
			fmt.Fprintf(b, "Throttle ratio: %.1f%% of observed periods\n", 100*float64(r.Events)/float64(r.Periods))
		}

		fmt.Fprintln(b, "Throttling Evolution:")

		for _, interval := range r.Intervals {
			fmt.Fprintf(
				b,
				"  %s: %d events, %.1fms, %.2f events/s\n",
				interval.At,
				interval.Events,
				float64(interval.Usec)/1000,
				float64(interval.Events)/interval.Seconds,
			)
		}
	}
}

func loadThrottleResults(dir string) ([]throttleResult, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	var rows []throttleResult

	for _, p := range paths {
		if filepath.Base(p) == summaryJsonFile {
			continue
		}

		r, e := readThrottle(p)
		if e != nil {
			return nil, fmt.Errorf("%s: %w", p, e)
		}

		rows = append(rows, r)
	}

	if len(rows) == 0 {
		return nil, errors.New("no individual Phase 2 evidence")
	}

	return rows, nil
}

func throttleCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("throttling", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	return throttleReport(*dir, out)
}
