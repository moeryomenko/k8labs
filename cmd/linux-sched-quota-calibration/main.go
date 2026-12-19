// linux-sched-quota-calibration computes the next offline quota sweep limit.
package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

func quantity(s string) (float64, error) {
	s = strings.TrimSpace(s)
	factor := 1000.0

	if strings.HasSuffix(s, "m") {
		s = strings.TrimSuffix(s, "m")
		factor = 1
	}

	v, err := strconv.ParseFloat(s, 64)

	v *= factor
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, fmt.Errorf("invalid CPU quantity")
	}

	return v, nil
}

func format(v float64) string {
	if v >= 1000 && math.Mod(v, 1000) == 0 {
		return strconv.FormatFloat(v/1000, 'f', -1, 64)
	}

	return strconv.FormatFloat(v, 'f', -1, 64) + "m"
}

func next(current string, observed, target, step float64) (string, error) {
	v, err := quantity(current)
	if err != nil {
		return "", err
	}

	if !validCalibrationSettings(observed, target, step) {
		return "", fmt.Errorf("invalid calibration settings")
	}

	v = adjustLimit(v, observed, target, step)
	if math.IsInf(v, 0) {
		return "", fmt.Errorf("limit overflow")
	}

	return format(v), nil
}

func validCalibrationSettings(observed, target, step float64) bool {
	return validCalibrationRatio(observed) && validCalibrationRatio(target) && validCalibrationStep(step)
}

func validCalibrationRatio(v float64) bool {
	return !math.IsNaN(v) && v >= 0 && v <= 1
}

func validCalibrationStep(step float64) bool {
	return !math.IsNaN(step) && step > 0 && step < 1
}

func adjustLimit(v, observed, target, step float64) float64 {
	if observed < target {
		return math.Max(1, v*step)
	}

	if observed > 0.9 {
		return v / step
	}

	return v
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-quota-calibration", flag.ContinueOnError)
	current := f.String("current", "", "current CPU limit")
	observed := f.Float64("observed", math.NaN(), "observed ratio")
	target := f.Float64("target", 0.1, "target ratio")
	step := f.Float64("step", 0.9, "step")

	floor := f.String("floor", "", "request floor")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}

	value, err := next(*current, *observed, *target, *step)
	if err != nil {
		return err
	}

	if *floor != "" {
		minValue, err := quantity(*floor)
		if err != nil {
			return err
		}

		v, err := quantity(value)
		if err != nil {
			return err
		}

		if v < minValue {
			return fmt.Errorf("cannot reach the target above the request floor %s", *floor)
		}
	}

	_, err = fmt.Fprintln(out, value)

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
