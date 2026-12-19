package cpulimitsworkload

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// Measurement is an observed value and its unit, never an inferred zero.
type Measurement struct {
	Value float64
	Unit  string
}

var (
	requestRate = regexp.MustCompile(`Requests/sec:\s*([0-9.]+)`)
	named50     = regexp.MustCompile(`(?m)^\s*50%\s+([0-9.]+)(us|µs|ms|s)\s*$`)
	named99     = regexp.MustCompile(`(?m)^\s*99%\s+([0-9.]+)(us|µs|ms|s)\s*$`)
	histogram   = regexp.MustCompile(`(?m)^\s*([0-9.]+)\s+([0-9.]+)\s+\d+\s+(?:[0-9.]+|inf)\s*$`)
	bogoInline  = regexp.MustCompile(`([0-9.]+)\s+bogo ops/s`)
	bogoTable   = regexp.MustCompile(
		`(?m)^stress-ng: info:\s+\[\d+\]\s+\S+\s+\d+\s+[0-9.]+\s+[0-9.]+\s+[0-9.]+\s+([0-9.]+)\s+[0-9.]+\s*$`,
	)
	fpsPattern = regexp.MustCompile(`fps=\s*([0-9.]+)`)
)

func observed(s string) (float64, error) {
	f, e := strconv.ParseFloat(s, 64)
	if e != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, fmt.Errorf("invalid measurement %q", s)
	}

	return f, nil
}

// ParseLoad parses one complete workload output. Missing or malformed values fail.
func ParseLoad(source, text string) (map[string]Measurement, error) {
	if len(text) > 16<<20 {
		return nil, fmt.Errorf("load output too large")
	}

	out := map[string]Measurement{}
	if err := parseLoadSource(source, text, out); err != nil {
		return nil, err
	}

	return out, nil
}

func parseLoadSource(source, text string, out map[string]Measurement) error {
	switch source {
	case workloadWrk2:
		return parseWrkLoad(text, out)
	case workloadStressNg:
		return parseStressLoad(text, out)
	case "ffmpeg":
		return parseFFmpegLoad(text, out)
	default:
		return fmt.Errorf("unknown load source %q", source)
	}
}

func parseWrkLoad(text string, out map[string]Measurement) error {
	rate := requestRate.FindStringSubmatch(text)
	if rate == nil {
		return fmt.Errorf("missing requests/sec")
	}

	n, e := observed(rate[1])
	if e != nil {
		return e
	}

	out["requests_per_second"] = Measurement{n, "requests/s"}

	a, b := named50.FindStringSubmatch(text), named99.FindStringSubmatch(text)
	if a != nil && b != nil {
		for i, m := range [][]string{a, b} {
			n, e = observed(m[1])
			if e != nil {
				return e
			}

			n = convertWrkLatency(n, m[2])
			key := []string{"latency_p50_ms", "latency_p99_ms"}[i]
			out[key] = Measurement{n, "ms"}
		}

		return nil
	}

	return parseLatencyHistogram(text, out)
}

func convertWrkLatency(n float64, unit string) float64 {
	switch unit {
	case "us", "µs":
		return n / 1000
	case "s":
		return n * 1000
	default:
		return n
	}
}

func parseStressLoad(text string, out map[string]Measurement) error {
	m := bogoInline.FindStringSubmatch(text)
	if m == nil {
		m = bogoTable.FindStringSubmatch(text)
	}

	if m == nil {
		return fmt.Errorf("missing bogo rate")
	}

	n, e := observed(m[1])
	if e != nil {
		return e
	}

	out["bogo_ops_per_second"] = Measurement{n, "ops/s"}

	return nil
}

func parseFFmpegLoad(text string, out map[string]Measurement) error {
	rows := fpsPattern.FindAllStringSubmatch(text, -1)
	if len(rows) == 0 {
		return fmt.Errorf("missing fps")
	}

	n, e := observed(rows[len(rows)-1][1])
	if e != nil {
		return e
	}

	out["frames_per_second"] = Measurement{n, "frames/s"}

	return nil
}

func parseLatencyHistogram(text string, out map[string]Measurement) error {
	rows := histogram.FindAllStringSubmatch(text, -1)
	if len(rows) == 0 {
		return fmt.Errorf("missing latency histogram")
	}

	best := [2]float64{math.Inf(1), math.Inf(1)}
	minPercentile, maxPercentile := 1.0, 0.0

	lastPercentile, lastValue := -1.0, -1.0
	for _, row := range rows {
		val, percentile, err := readHistogramRow(row, lastPercentile, lastValue)
		if err != nil {
			return err
		}

		lastPercentile, lastValue = percentile, val
		minPercentile = math.Min(minPercentile, percentile)
		maxPercentile = math.Max(maxPercentile, percentile)
		updateHistogramBest(out, &best, val, percentile)
	}

	if minPercentile > .5 || maxPercentile < .99 {
		return fmt.Errorf("incomplete latency histogram")
	}

	return nil
}

func readHistogramRow(row []string, lastPercentile, lastValue float64) (val, percentile float64, err error) {
	var e error

	val, e = observed(row[1])
	if e != nil {
		return 0, 0, e
	}

	percentile, e = observed(row[2])
	if e != nil || percentile > 1 {
		return 0, 0, fmt.Errorf("invalid percentile")
	}

	if percentile < lastPercentile || val < lastValue {
		return 0, 0, fmt.Errorf("nonmonotonic histogram")
	}

	return val, percentile, nil
}

func updateHistogramBest(out map[string]Measurement, best *[2]float64, val, percentile float64) {
	for i, target := range []float64{.5, .99} {
		diff := math.Abs(percentile - target)
		if diff < best[i] {
			best[i] = diff
			out[[]string{"latency_p50_ms", "latency_p99_ms"}[i]] = Measurement{val, "ms"}
		}
	}
}
