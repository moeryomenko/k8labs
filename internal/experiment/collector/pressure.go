package collector

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

type PressureLine struct {
	Avg10, Avg60, Avg300 float64
	TotalUsec            uint64
}
type Pressure struct {
	Some PressureLine
	Full *PressureLine
}

// ParsePressure keeps the cumulative total in microseconds and rejects missing,
// duplicated, malformed or non-finite fields. Full may be absent on kernels
// or sources that do not provide it.
func ParsePressure(r io.Reader) (Pressure, error) {
	var out Pressure

	seen := map[string]bool{}

	data, err := io.ReadAll(io.LimitReader(r, 65537))
	if err != nil {
		return Pressure{}, err
	}

	if len(data) > 65536 {
		return Pressure{}, errors.New("pressure input too large")
	}

	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 1024), 65536)

	for s.Scan() {
		fields := strings.Fields(s.Text())
		if err := recordPressureLineHeader(fields, seen); err != nil {
			return Pressure{}, err
		}

		values, err := parsePressureFields(fields)
		if err != nil {
			return Pressure{}, err
		}

		if err := parsePressureLine(&out, fields, values); err != nil {
			return Pressure{}, err
		}
	}

	if err := s.Err(); err != nil {
		return Pressure{}, err
	}

	if !seen["some"] {
		return Pressure{}, errors.New("missing some pressure")
	}

	return out, nil
}

func recordPressureLineHeader(fields []string, seen map[string]bool) error {
	if len(fields) != 5 || (fields[0] != "some" && fields[0] != "full") || seen[fields[0]] {
		return errors.New("malformed pressure line")
	}

	seen[fields[0]] = true

	return nil
}

func parsePressureFields(fields []string) (map[string]string, error) {
	values := map[string]string{}

	for _, f := range fields[1:] {
		k, v, ok := strings.Cut(f, "=")
		if !ok || values[k] != "" {
			return nil, errors.New("invalid pressure field")
		}

		values[k] = v
	}

	if len(values) != 4 {
		return nil, errors.New("missing pressure field")
	}

	return values, nil
}

func parsePressureAverage(values map[string]string, key string) (float64, error) {
	v, e := strconv.ParseFloat(values[key], 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
		return 0, errors.New("invalid pressure average")
	}

	return v, nil
}

func parsePressureLine(
	out *Pressure,
	fields []string,
	values map[string]string,
) error {
	var (
		line PressureLine
		err  error
	)
	if line.Avg10, err = parsePressureAverage(values, "avg10"); err != nil {
		return err
	}

	if line.Avg60, err = parsePressureAverage(values, "avg60"); err != nil {
		return err
	}

	if line.Avg300, err = parsePressureAverage(values, "avg300"); err != nil {
		return err
	}

	if line.TotalUsec, err = strconv.ParseUint(values["total"], 10, 64); err != nil {
		return err
	}

	if fields[0] == "some" {
		out.Some = line
	} else {
		out.Full = &line
	}

	return nil
}

// PressureDelta rejects resets and a changed full-pressure capability.
func PressureDelta(b, a Pressure) (some uint64, full *uint64, err error) {
	if a.Some.TotalUsec < b.Some.TotalUsec || (a.Full == nil) != (b.Full == nil) {
		return 0, nil, errors.New("pressure counters reset or capability changed")
	}

	some = a.Some.TotalUsec - b.Some.TotalUsec
	if a.Full != nil {
		if a.Full.TotalUsec < b.Full.TotalUsec {
			return 0, nil, errors.New("full pressure counter reset")
		}

		v := a.Full.TotalUsec - b.Full.TotalUsec
		full = &v
	}

	return some, full, nil
}
