package collector

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
)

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
	out := Metric{Source: source}
	var m []string
	var err error
	switch source {
	case "wrk2-p99-ms":
		m = wrk.FindStringSubmatch(text)
		out.Unit = "ms"
		if m != nil {
			out.Value, err = number(m[1])
			if m[2] == "us" {
				out.Value /= 1000
			}
			if m[2] == "s" {
				out.Value *= 1000
			}
		}
	case "pgbench-tps":
		m = pg.FindStringSubmatch(text)
		out.Unit = "transactions/s"
		if m != nil {
			out.Value, err = number(m[1])
		}
	case "stress-ng-bogo":
		m = stress.FindStringSubmatch(text)
		out.Unit = "bogo-ops/s"
		if m != nil {
			out.Value, err = number(m[1])
		}
	case "ffmpeg-fps":
		out.Unit = "frames/s"
		rows := frame.FindAllStringSubmatch(text, -1)
		if len(rows) > 0 {
			m = rows[len(rows)-1]
			out.Value, err = number(m[1])
			if duration > 0 {
				out.Value /= duration
			} else {
				err = errors.New("invalid duration")
			}
		}
	case "ffmpeg-fps-window":
		out.Unit = "frames/s"
		rows := progress.FindAllStringSubmatch(text, -1)
		if len(rows) > 0 {
			m = rows[0]
			if duration <= 0 || warmup < 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
				return Metric{}, errors.New("invalid measurement window")
			}
			var start, end, last, lastAt float64
			haveStart, haveEnd := warmup == 0, false
			windowEnd := warmup + duration
			if math.IsInf(windowEnd, 0) {
				return Metric{}, errors.New("invalid measurement window")
			}
			for i, row := range rows {
				f, e := number(row[1])
				if e != nil {
					return Metric{}, e
				}
				h, _ := number(row[2])
				minimum, _ := number(row[3])
				sec, _ := number(row[4])
				if minimum >= 60 || sec >= 60 {
					return Metric{}, errors.New("invalid FFmpeg elapsed time")
				}
				at := h*3600 + minimum*60 + sec
				if i > 0 && at < lastAt {
					return Metric{}, errors.New("FFmpeg elapsed time reset")
				}
				lastAt = at
				if i > 0 && f < last {
					return Metric{}, errors.New("FFmpeg frame counter reset")
				}
				last = f
				if at <= warmup {
					start = f
					haveStart = true
				}
				if at > warmup && at <= windowEnd {
					end = f
					haveEnd = true
				}
			}
			if !haveStart || !haveEnd || lastAt < windowEnd {
				return Metric{}, errors.New("insufficient FFmpeg window coverage")
			}
			out.Value = (end - start) / duration
		}
	default:
		return Metric{}, fmt.Errorf("unknown metric source %q", source)
	}
	if m == nil {
		return Metric{}, fmt.Errorf("missing %s metric", source)
	}
	if err != nil || math.IsNaN(out.Value) || math.IsInf(out.Value, 0) {
		return Metric{}, errors.New("invalid metric value")
	}
	return out, nil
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
