package cpuhistorical

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var stressRow = regexp.MustCompile(`(?m)\bcpu\s+(\d+)\s+(\d+\.\d+)\s+(\d+\.\d+)\s+(\d+\.\d+)\s+(\d+\.\d+)\s+(\d+\.\d+)`)

// ParseStress extracts one recorded stress-ng CPU result without inventing
// values when the workload did not report a result.
func ParseStress(raw []byte) (map[string]float64, error) {
	if len(raw) == 0 || len(raw) > 8<<20 {
		return nil, errors.New("invalid stress output size")
	}

	rows := stressRow.FindAllSubmatch(raw, 2)
	if len(rows) != 1 {
		return nil, errors.New("missing or ambiguous stress CPU row")
	}

	keys := []string{
		"bogo_ops",
		"real_time",
		"user_time",
		"system_time",
		"bogo_ops_per_sec_real",
		"bogo_ops_per_sec_total",
	}

	result := make(map[string]float64, len(keys))
	for i, key := range keys {
		v, err := strconv.ParseFloat(string(rows[0][i+1]), 64)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, errors.New("invalid stress value")
		}

		result[key] = v
	}

	return result, nil
}

type TraceSummary struct {
	Scope            string            `json:"scope"`
	DurationSeconds  float64           `json:"trace_duration_seconds"`
	TotalEvents      uint64            `json:"total_events"`
	EventCounts      map[string]uint64 `json:"event_counts"`
	UsageUsec        uint64            `json:"usage_usec_delta"`
	ThrottledUsec    uint64            `json:"throttled_usec_delta"`
	ThrottledPeriods uint64            `json:"nr_throttled_delta"`
	ThrottledShare   *float64          `json:"throttled_share"`
}

// AnalyzeTrace summarizes the legacy Phase 5 CSV and paired cgroup counters.
// These aggregate events do not prove target PID attribution or causality.
func AnalyzeTrace(raw []byte, before, after map[string]uint64) (TraceSummary, error) {
	var out TraceSummary

	r, index, rErr := readTraceHeader(raw)
	if rErr != nil {
		return out, rErr
	}

	counts, count, first, last, eventsErr := readHistoricalTraceEvents(r, index)
	if eventsErr != nil {
		return out, eventsErr
	}

	delta := map[string]uint64{}
	if err := calculateCgroupDeltas(before, after, delta); err != nil {
		return out, err
	}

	out = TraceSummary{
		Scope:            "offline aggregate; target identity, collection completeness and causality are not established",
		DurationSeconds:  float64(last-first) / 1e9,
		TotalEvents:      count,
		EventCounts:      counts,
		UsageUsec:        delta["usage_usec"],
		ThrottledUsec:    delta["throttled_usec"],
		ThrottledPeriods: delta["nr_throttled"],
	}

	denom := float64(out.UsageUsec) + float64(out.ThrottledUsec)
	if denom > 0 {
		v := float64(out.ThrottledUsec) / denom
		out.ThrottledShare = &v
	}

	return out, nil
}

func readHistoricalTraceEvents(
	r *csv.Reader,
	index map[string]int,
) (counts map[string]uint64, count, first, last uint64, err error) {
	counts = map[string]uint64{}

	for {
		row, e := r.Read()
		if errors.Is(e, io.EOF) {
			break
		}

		if e != nil {
			return nil, 0, 0, 0, e
		}

		stamp, event, e := parseHistoricalTraceRow(row, index, last, count)
		if e != nil {
			return nil, 0, 0, 0, e
		}

		if count == 0 {
			first = stamp
		}

		last = stamp

		count++
		if count > 1_000_000 {
			return nil, 0, 0, 0, errors.New("too many trace rows")
		}

		counts[event]++
	}

	if count < 2 || last == first {
		return nil, 0, 0, 0, errors.New("trace has no measurable duration")
	}

	return counts, count, first, last, nil
}

func parseHistoricalTraceRow(
	row []string,
	index map[string]int,
	last, count uint64,
) (stamp uint64, event string, err error) {
	var e error

	stamp, e = strconv.ParseUint(strings.TrimSpace(row[index["timestamp_ns"]]), 10, 64)
	if e != nil {
		return 0, "", errors.New("invalid timestamp")
	}

	if _, e = strconv.ParseUint(strings.TrimSpace(row[index["pid"]]), 10, 64); e != nil {
		return 0, "", errors.New("invalid PID")
	}

	event = strings.TrimSpace(row[index["event"]])
	if event == "" {
		return 0, "", errors.New("empty event")
	}

	if count > 0 && stamp < last {
		return 0, "", errors.New("trace timestamps decrease")
	}

	return stamp, event, nil
}

func calculateCgroupDeltas(before, after, delta map[string]uint64) error {
	for _, key := range []string{"usage_usec", "throttled_usec", "nr_throttled"} {
		a, ok := before[key]
		if !ok {
			return fmt.Errorf("missing before %s", key)
		}

		b, ok := after[key]
		if !ok || b < a {
			return fmt.Errorf("missing or reset after %s", key)
		}

		delta[key] = b - a
	}

	return nil
}

func readTraceHeader(raw []byte) (*csv.Reader, map[string]int, error) {
	if len(raw) == 0 || len(raw) > 64<<20 {
		return nil, nil, errors.New("invalid trace size")
	}

	r := csv.NewReader(bytes.NewReader(raw))

	header, err := r.Read()
	if err != nil {
		return nil, nil, err
	}

	index := map[string]int{}

	for i, k := range header {
		if k == "" {
			return nil, nil, errors.New("empty column")
		}

		if _, ok := index[k]; ok {
			return nil, nil, errors.New("duplicate column")
		}

		index[k] = i
	}

	for _, k := range []string{"timestamp_ns", "event", "pid", "comm"} {
		if _, ok := index[k]; !ok {
			return nil, nil, fmt.Errorf("missing column %s", k)
		}
	}

	return r, index, nil
}

type BPFSummary struct {
	Scope   string   `json:"scope"`
	Samples []uint64 `json:"reported_switch_samples"`
	Mean    float64  `json:"mean_reported_switch_sample"`
	Max     uint64   `json:"max_reported_switch_sample"`
}

// AnalyzeBPFText preserves values labelled switches/sec without asserting that
// the source interval or capture completeness makes them a measured rate.
func AnalyzeBPFText(raw []byte) (BPFSummary, error) {
	if len(raw) == 0 || len(raw) > 16<<20 {
		return BPFSummary{}, errors.New("invalid BPF text size")
	}

	s := BPFSummary{Scope: "offline source-labelled samples; interval, target identity and completeness are unverified"}

	var total float64

	for _, line := range strings.Split(string(raw), "\n") {
		_, value, ok := strings.Cut(line, "switches/sec=")
		if !ok {
			continue
		}

		fields := strings.Fields(value)
		if len(fields) != 1 {
			return BPFSummary{}, errors.New("invalid switch sample")
		}

		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return BPFSummary{}, errors.New("invalid switch sample")
		}

		s.Samples = append(s.Samples, n)

		total += float64(n)
		if n > s.Max {
			s.Max = n
		}

		if len(s.Samples) > 1_000_000 {
			return BPFSummary{}, errors.New("too many samples")
		}
	}

	if len(s.Samples) == 0 {
		return BPFSummary{}, errors.New("no switch samples")
	}

	s.Mean = total / float64(len(s.Samples))

	return s, nil
}

// ParseWRK accepts one complete marked result and converts microseconds to
// milliseconds without treating a missing percentile as zero.
func ParseWRK(raw []byte) (map[string]float64, error) {
	if len(raw) == 0 || len(raw) > 8<<20 {
		return nil, errors.New("invalid wrk output size")
	}

	return parseMarkedWRKResults(raw)
}

func parseMarkedWRKResults(raw []byte) (map[string]float64, error) {
	text := string(raw)

	const (
		start = "---WRK_RESULTS_START---"
		end   = "---WRK_RESULTS_END---"
	)
	if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 {
		return nil, errors.New("missing or ambiguous wrk result markers")
	}

	_, text, _ = strings.Cut(text, start)

	body, _, ok := strings.Cut(text, end)
	if !ok {
		return nil, errors.New("invalid wrk markers")
	}

	result := map[string]float64{}
	if err := parseWRKRows(body, result); err != nil {
		return nil, err
	}

	for key, v := range result {
		if strings.HasPrefix(key, "latency_") && strings.HasSuffix(key, "_us") {
			derived := strings.TrimSuffix(key, "_us") + "_ms"
			if _, exists := result[derived]; exists {
				return nil, errors.New("conflicting wrk units")
			}

			result[derived] = v / 1000
		}
	}

	if len(result) == 0 {
		return nil, errors.New("empty wrk result")
	}

	return result, nil
}

func parseWRKRows(body string, result map[string]float64) error {
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ",", 2)
		if len(parts) != 2 || parts[0] == "" {
			return errors.New("invalid wrk row")
		}

		if _, ok := result[parts[0]]; ok {
			return errors.New("duplicate wrk key")
		}

		v, err := strconv.ParseFloat(parts[1], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return errors.New("invalid wrk value")
		}

		result[parts[0]] = v
	}

	return nil
}
