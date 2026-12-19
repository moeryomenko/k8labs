package tuning

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// CPUStat preserves all kernel counters, including fields unknown to this
// version, so raw observations remain available to the evidence writer.
type CPUStat map[string]uint64

func ReadCPUStat(r io.Reader) (CPUStat, error) {
	data, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 1<<20 {
		return nil, errors.New("cpu.stat too large")
	}

	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 1024), 1<<20)

	out := CPUStat{}

	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 2 {
			return nil, errors.New("malformed cpu.stat line")
		}

		if _, ok := out[fields[0]]; ok {
			return nil, errors.New("duplicate cpu.stat counter")
		}

		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, err
		}

		out[fields[0]] = v
	}

	if err := scan.Err(); err != nil {
		return nil, err
	}

	for _, name := range []string{"usage_usec", "user_usec", "system_usec"} {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("missing counter %s", name)
		}
	}

	return out, nil
}

func CPUStatDelta(before, after CPUStat) (CPUStat, error) {
	if len(before) == 0 || len(before) != len(after) {
		return nil, errors.New("counter set changed")
	}

	delta := make(CPUStat, len(before))
	for k, v := range before {
		a, ok := after[k]
		if !ok {
			return nil, errors.New("counter set changed")
		}

		if a < v {
			return nil, fmt.Errorf("counter %s reset", k)
		}

		delta[k] = a - v
	}

	return delta, nil
}
