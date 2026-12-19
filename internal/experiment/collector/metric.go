package collector

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
)

const metricFramesUnit = "frames/s"

var (
	wrk      = regexp.MustCompile(`(?m)^\s*99\.000%\s+([0-9.]+)(us|ms|s)\b`)
	pg       = regexp.MustCompile(`(?m)^tps\s*=\s*(\d+(?:\.\d+)?)(?:\s|$)`)
	frame    = regexp.MustCompile(`frame=\s*(\d+)(?:\s|$)`)
	fps      = regexp.MustCompile(`fps=\s*(\d+(?:\.\d+)?)(?:\s|$)`)
	progress = regexp.MustCompile(`frame=\s*(\d+)\s+[^\r\n]*?elapsed=(\d+):(\d+):(\d+(?:\.\d+)?)(?:\s|$)`)
	stress   = regexp.MustCompile(
		`(?m)stress-ng:\s*info:\s*\[\s*\d+\]\s+[A-Za-z0-9_-]+\s+\d+\s+[\d.]+\s+[\d.]+\s+[\d.]+\s+([\d.]+)\s+[\d.]+\s*$`,
	)
)

// ParseReportedFPS returns FFmpeg's final reported average for cross-checks.
func ParseReportedFPS(text string) (float64, error) {
	if len(text) > 16<<20 {
		return 0, errors.New("metric artifact too large")
	}

	rows := fps.FindAllStringSubmatch(text, -1)
	if len(rows) == 0 {
		return 0, errors.New("missing FFmpeg fps")
	}

	return number(rows[len(rows)-1][1])
}

// Metric preserves each legacy primary outcome and its original unit.
type Metric struct {
	Source string
	Value  float64
	Unit   string
}

func number(s string) (float64, error) {
	f, e := strconv.ParseFloat(s, 64)
	if e != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, errors.New("invalid metric")
	}

	return f, nil
}

// ParseMetric uses the named source; warmup is applied only to the FFmpeg
// window metric. For FFmpeg, samples at or before each boundary are used;
// the log must reach the end boundary and contain an in-window observation.
// With zero warmup, zero frames is the initial baseline. Text must be complete.
func ParseMetric(source, text string, duration, warmup float64) (Metric, error) {
	if err := validateMetricInput(text, duration, warmup); err != nil {
		return Metric{}, err
	}

	parsed, err := parseMetricSource(source, text, duration, warmup)
	if err != nil {
		return Metric{}, err
	}

	out := Metric{Source: source, Value: parsed.value, Unit: parsed.unit}
	if !parsed.matched {
		return Metric{}, fmt.Errorf("missing %s metric", source)
	}

	if parsed.err != nil || math.IsNaN(out.Value) || math.IsInf(out.Value, 0) {
		return Metric{}, errors.New("invalid metric value")
	}

	return out, nil
}

type metricResult struct {
	value   float64
	unit    string
	matched bool
	err     error
}

func parseMetricSource(source, text string, duration, warmup float64) (metricResult, error) {
	switch source {
	case "wrk2-p99-ms":
		return parseWrkMetric(text), nil
	case "pgbench-tps":
		return parsePgMetric(text), nil
	case "stress-ng-bogo":
		return parseStressMetric(text), nil
	case "ffmpeg-fps":
		return parseFFmpegFPSMetric(text, duration), nil
	case "ffmpeg-fps-window":
		return parseFFmpegWindowMetric(text, duration, warmup)
	default:
		return metricResult{}, fmt.Errorf("unknown metric source %q", source)
	}
}

func parseWrkMetric(text string) metricResult {
	m := wrk.FindStringSubmatch(text)
	if m == nil {
		return metricResult{unit: "ms"}
	}

	value, err := number(m[1])
	if m[2] == "us" {
		value /= 1000
	}

	if m[2] == "s" {
		value *= 1000
	}

	return metricResult{value: value, unit: "ms", matched: true, err: err}
}

func parsePgMetric(text string) metricResult {
	m := pg.FindStringSubmatch(text)
	if m == nil {
		return metricResult{unit: "transactions/s"}
	}

	value, err := number(m[1])

	return metricResult{value: value, unit: "transactions/s", matched: true, err: err}
}

func parseStressMetric(text string) metricResult {
	m := stress.FindStringSubmatch(text)
	if m == nil {
		return metricResult{unit: "bogo-ops/s"}
	}

	value, err := number(m[1])

	return metricResult{value: value, unit: "bogo-ops/s", matched: true, err: err}
}

func parseFFmpegFPSMetric(text string, duration float64) metricResult {
	rows := frame.FindAllStringSubmatch(text, -1)
	if len(rows) == 0 {
		return metricResult{unit: metricFramesUnit}
	}

	m := rows[len(rows)-1]

	value, err := number(m[1])
	if duration > 0 {
		value /= duration
	} else {
		err = errors.New("invalid duration")
	}

	return metricResult{value: value, unit: metricFramesUnit, matched: true, err: err}
}

func parseFFmpegWindowMetric(text string, duration, warmup float64) (metricResult, error) {
	rows := progress.FindAllStringSubmatch(text, -1)
	if len(rows) == 0 {
		return metricResult{unit: metricFramesUnit}, nil
	}

	if duration <= 0 || warmup < 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return metricResult{}, errors.New("invalid measurement window")
	}

	windowEnd := warmup + duration
	if math.IsInf(windowEnd, 0) {
		return metricResult{}, errors.New("invalid measurement window")
	}

	value, err := reduceFFmpegWindowRows(rows, warmup, windowEnd, duration)
	if err != nil {
		return metricResult{}, err
	}

	return metricResult{value: value, unit: metricFramesUnit, matched: true}, nil
}

func reduceFFmpegWindowRows(rows [][]string, warmup, windowEnd, duration float64) (float64, error) {
	state := ffmpegWindowState{haveStart: warmup == 0}
	for i, row := range rows {
		if err := state.apply(i, row, warmup, windowEnd); err != nil {
			return 0, err
		}
	}

	if !state.haveStart || !state.haveEnd || state.lastAt < windowEnd {
		return 0, errors.New("insufficient FFmpeg window coverage")
	}

	return (state.end - state.start) / duration, nil
}

type ffmpegWindowState struct {
	start, end, last, lastAt float64
	haveStart, haveEnd       bool
}

func (s *ffmpegWindowState) apply(index int, row []string, warmup, windowEnd float64) error {
	f, at, err := parseFFmpegProgressRow(row)
	if err != nil {
		return err
	}

	if index > 0 && at < s.lastAt {
		return errors.New("FFmpeg elapsed time reset")
	}

	s.lastAt = at
	if index > 0 && f < s.last {
		return errors.New("FFmpeg frame counter reset")
	}

	s.last = f
	if at <= warmup {
		s.start = f
		s.haveStart = true
	}

	if at > warmup && at <= windowEnd {
		s.end = f
		s.haveEnd = true
	}

	return nil
}

func parseFFmpegProgressRow(row []string) (frame, at float64, err error) {
	f, err := number(row[1])
	if err != nil {
		return 0, 0, err
	}

	h, _ := number(row[2])
	minimum, _ := number(row[3])

	sec, _ := number(row[4])
	if minimum >= 60 || sec >= 60 {
		return 0, 0, errors.New("invalid FFmpeg elapsed time")
	}

	return f, h*3600 + minimum*60 + sec, nil
}

func validateMetricInput(text string, duration, warmup float64) error {
	if len(text) > 16<<20 {
		return errors.New("metric artifact too large")
	}

	if math.IsNaN(duration) || math.IsInf(duration, 0) || math.IsNaN(warmup) || math.IsInf(warmup, 0) || duration <= 0 ||
		warmup < 0 {
		return errors.New("invalid measurement window")
	}

	return nil
}
