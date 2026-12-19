package collector

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// TraceSummary records paired wakeup-to-run latency in nanoseconds. Unmatched
// events can occur at capture boundaries and are explicitly counted.
type TraceSummary struct {
	LatencyNS                                     []uint64
	Migrations, UnmatchedSwitches, PendingWakeups uint64
}

// ReduceTrace consumes sched-trace.bt CSV for explicitly selected target PIDs.
// Caller must independently verify PID identity throughout the window and
// supply observed capabilities, probe coverage and loss accounting.
func ReduceTrace(r io.Reader, targets map[uint64]bool, quality Quality) (TraceSummary, error) {
	var out TraceSummary

	c, cErr := openValidatedTrace(r, targets, quality)
	if cErr != nil {
		return out, cErr
	}

	pending := map[uint64]uint64{}

	var last uint64

	count := 0

	for {
		row, e := c.Read()
		if errors.Is(e, io.EOF) {
			break
		}

		if e != nil {
			return TraceSummary{}, e
		}

		count++
		if count > 1000000 {
			return TraceSummary{}, errors.New("too many trace events")
		}

		ts, e := parseTraceRow(row, count, last)
		if e != nil {
			return TraceSummary{}, e
		}

		last = ts
		if err := recordTraceEvent(targets, &out, pending, row, ts); err != nil {
			return TraceSummary{}, err
		}
	}

	out.PendingWakeups = uint64(len(pending))
	if len(out.LatencyNS) == 0 {
		return TraceSummary{}, errors.New("no paired wakeup events")
	}

	return out, nil
}

func parseTraceRow(row []string, count int, last uint64) (uint64, error) {
	ts, e := strconv.ParseUint(row[0], 10, 64)
	if e != nil || (count > 1 && ts < last) {
		return 0, errors.New("invalid trace timestamps")
	}

	for _, index := range []int{1, 2, 5} {
		if _, e = strconv.ParseUint(row[index], 10, 64); e != nil {
			return 0, errors.New("invalid trace identity")
		}
	}

	return ts, nil
}

func recordTraceEvent(
	targets map[uint64]bool,
	out *TraceSummary,
	pending map[uint64]uint64,
	row []string,
	ts uint64,
) error {
	if _, e := strconv.ParseInt(row[7], 10, 32); e != nil {
		return errors.New("invalid trace priority")
	}

	id, _ := strconv.ParseUint(row[5], 10, 64)
	switch row[4] {
	case "sched_wakeup", "sched_wakeup_new":
		if targets[id] {
			if _, exists := pending[id]; !exists {
				pending[id] = ts
			}
		}
	case "sched_switch":
		if targets[id] {
			if wake, ok := pending[id]; ok {
				out.LatencyNS = append(out.LatencyNS, ts-wake)

				delete(pending, id)
			} else {
				out.UnmatchedSwitches++
			}
		}
	case "sched_migrate_task":
		if targets[id] {
			out.Migrations++
		}
	default:
		return fmt.Errorf("unknown trace event %q", row[4])
	}

	return nil
}

func openValidatedTrace(r io.Reader, targets map[uint64]bool, quality Quality) (*csv.Reader, error) {
	if err := quality.ValidateTrace(); err != nil {
		return nil, err
	}

	if len(targets) == 0 {
		return nil, errors.New("no workload PIDs")
	}

	data, err := io.ReadAll(io.LimitReader(r, (64<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 64<<20 {
		return nil, errors.New("trace too large")
	}

	c := csv.NewReader(bytes.NewReader(data))
	c.FieldsPerRecord = 8

	header, err := c.Read()
	if err != nil {
		return nil, err
	}

	expected := []string{"ts_ns", fieldCpu, "pid", "comm", "event", "target_pid", "target_comm", "prio"}
	for i, v := range expected {
		if header[i] != v {
			return nil, errors.New("invalid trace header")
		}
	}

	return c, nil
}
