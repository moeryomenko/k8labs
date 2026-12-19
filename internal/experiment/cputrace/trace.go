// Package cputrace summarizes unqualified recorded scheduler traces.
package cputrace

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Columns returns a copy of the stable normalized trace CSV contract.
func Columns() []string {
	return []string{
		"protocol",
		"run_id",
		"block_id",
		"cell_id",
		"source",
		"event",
		"ts_ns",
		"cpu",
		"pid",
		"tgid",
		"comm",
		"target_pid",
		"latency_ns",
		"runtime_ns",
		"prev_state",
		"cgroup_path",
	}
}

type Event struct {
	Kind            string
	Timestamp, PID  uint64
	Target, Runtime *uint64
	Row             []string
}

// Value returns one normalized source column, or an empty string if absent.
func (e Event) Value(name string) string {
	for i, column := range Columns() {
		if name == column && i < len(e.Row) {
			return e.Row[i]
		}
	}
	return ""
}

func optionalUint(s string) (*uint64, error) {
	if s == "" {
		return nil, nil
	}
	v, e := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if e != nil {
		return nil, e
	}
	return &v, nil
}

// ParseCSV rejects malformed rows rather than accepting partial evidence.
func ParseCSV(raw []byte) ([]Event, error) {
	columns := Columns()
	if len(raw) == 0 || len(raw) > 64<<20 || !utf8.Valid(raw) {
		return nil, errors.New("invalid trace size")
	}
	r := csv.NewReader(bytes.NewReader(raw))
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	ts, tsErr := indexTraceColumns(header, index)
	if tsErr != nil {
		return nil, tsErr
	}
	r.FieldsPerRecord = len(header)
	var events []Event
	for {
		row, e := r.Read()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, e
		}
		get := func(k string) string {
			if i, ok := index[k]; ok {
				return row[i]
			}
			return ""
		}
		kind := strings.TrimSpace(get("event"))
		stamp, e := strconv.ParseUint(strings.TrimSpace(get(ts)), 10, 64)
		if e != nil || kind == "" {
			return nil, errors.New("invalid event identity")
		}
		pid, e := strconv.ParseUint(strings.TrimSpace(get("pid")), 10, 64)
		if e != nil {
			return nil, errors.New("invalid event PID")
		}
		targetText := get("target_pid")
		if targetText == "" {
			targetText = get("next_pid")
		}
		target, e := optionalUint(targetText)
		if e != nil {
			return nil, errors.New("invalid target PID")
		}
		runtime, e := optionalUint(get("runtime_ns"))
		if e != nil {
			return nil, errors.New("invalid runtime")
		}
		normalized := make([]string, len(columns))
		for i, k := range columns {
			normalized[i] = get(k)
		}
		normalized[6] = strconv.FormatUint(stamp, 10)
		if target != nil {
			normalized[11] = strconv.FormatUint(*target, 10)
		}
		events = append(events, Event{kind, stamp, pid, target, runtime, normalized})
		if len(events) > 1000000 {
			return nil, errors.New("too many trace rows")
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Timestamp < events[j].Timestamp })
	return events, nil
}

func indexTraceColumns(header []string, index map[string]int) (string, error) {
	for i, k := range header {
		if k == "" {
			return "", errors.New("empty trace column")
		}
		if _, ok := index[k]; ok {
			return "", errors.New("duplicate trace column")
		}
		index[k] = i
	}
	ts := "ts_ns"
	if _, ok := index[ts]; !ok {
		ts = "timestamp"
	}
	for _, k := range []string{"event", ts, "pid"} {
		if _, ok := index[k]; !ok {
			return "", fmt.Errorf("missing trace column %s", k)
		}
	}
	return ts, nil
}

type Interval struct {
	PID      uint64 `json:"pid"`
	Start    uint64 `json:"start_ts_ns"`
	End      uint64 `json:"end_ts_ns"`
	Duration uint64 `json:"duration_ns"`
}
type Delay struct {
	PID    uint64 `json:"pid"`
	Wakeup uint64 `json:"wakeup_ts_ns"`
	Switch uint64 `json:"switch_ts_ns"`
	Delay  uint64 `json:"delay_ns"`
}
type TimedEvent struct {
	PID       uint64 `json:"pid"`
	Event     string `json:"event"`
	Timestamp uint64 `json:"ts_ns"`
}
type RuntimeSample struct {
	PID       uint64 `json:"pid"`
	Timestamp uint64 `json:"ts_ns"`
	Runtime   uint64 `json:"runtime_ns"`
}
type Summary struct {
	Protocol          string            `json:"protocol"`
	Qualification     string            `json:"qualification"`
	TargetPIDs        []uint64          `json:"target_pids"`
	Delays            []Delay           `json:"run_queue_delays_ns"`
	OnCPU             []Interval        `json:"on_cpu_intervals_ns"`
	OffCPU            []Interval        `json:"off_cpu_intervals_ns"`
	Switches          map[string]uint64 `json:"context_switches"`
	Throttle          []TimedEvent      `json:"throttle_events"`
	Runtime           []RuntimeSample   `json:"runtime_samples_ns"`
	AmbiguousWakeups  uint64            `json:"ambiguous_wakeups"`
	UnmatchedSwitches uint64            `json:"unmatched_switches"`
	PendingWakeups    uint64            `json:"pending_wakeups"`
}

func related(e Event, targets map[uint64]bool) bool {
	return targets[e.PID] || e.Target != nil && targets[*e.Target]
}

// Summarize pairs explicit target PIDs. It does not verify PID identity,
// collection coverage, lost events or ownership; callers must do so.
func Summarize(events []Event, ids []uint64) (Summary, error) {
	s := Summary{
		Protocol:      "cpu-limits-v1",
		Qualification: "Unqualified trace: PID identity continuity, collection coverage, lost events and ownership are not established by this summary.",
		TargetPIDs:    []uint64{},
		Delays:        []Delay{},
		OnCPU:         []Interval{},
		OffCPU:        []Interval{},
		Switches:      map[string]uint64{},
		Throttle:      []TimedEvent{},
		Runtime:       []RuntimeSample{},
	}
	if len(ids) == 0 {
		return s, errors.New("explicit target PIDs required")
	}
	targets := map[uint64]bool{}
	for _, id := range ids {
		if id == 0 || targets[id] {
			return s, errors.New("invalid or duplicate target PID")
		}
		targets[id] = true
		s.TargetPIDs = append(s.TargetPIDs, id)
	}
	sort.Slice(s.TargetPIDs, func(i, j int) bool { return s.TargetPIDs[i] < s.TargetPIDs[j] })
	ordered := append([]Event(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Timestamp < ordered[j].Timestamp })
	var groupTs uint64
	first := true
	seenAt := map[uint64]bool{}
	for _, e := range ordered {
		if !related(e, targets) {
			continue
		}
		if first || e.Timestamp != groupTs {
			seenAt = map[uint64]bool{}
			groupTs = e.Timestamp
			first = false
		}
		idsAt := []uint64{}
		if targets[e.PID] {
			idsAt = append(idsAt, e.PID)
		}
		if e.Target != nil && targets[*e.Target] && *e.Target != e.PID {
			idsAt = append(idsAt, *e.Target)
		}
		for _, id := range idsAt {
			if seenAt[id] {
				return s, errors.New("ambiguous same-timestamp target events")
			}
			seenAt[id] = true
		}
	}
	pending := map[uint64]uint64{}
	ambiguous := map[uint64]bool{}
	on := map[uint64]uint64{}
	off := map[uint64]uint64{}
	for _, e := range ordered {
		if !related(e, targets) {
			continue
		}
		switch e.Kind {
		case schedWakeupLabel, "sched_wakeup_new":
			id := e.PID
			if e.Target != nil {
				id = *e.Target
			}
			if targets[id] {
				if _, ok := pending[id]; ok {
					delete(pending, id)
					ambiguous[id] = true
					s.AmbiguousWakeups++
				} else if !ambiguous[id] {
					pending[id] = e.Timestamp
				}
			}
		case "sched_switch":
			if targets[e.PID] && (e.Target == nil || *e.Target != e.PID) {
				if start, ok := on[e.PID]; ok {
					s.OnCPU = append(s.OnCPU, Interval{e.PID, start, e.Timestamp, e.Timestamp - start})
					delete(on, e.PID)
				}
				off[e.PID] = e.Timestamp
			}
			var in *uint64
			if e.Target != nil && targets[*e.Target] {
				in = e.Target
			} else if e.Target == nil && targets[e.PID] {
				id := e.PID
				in = &id
			}
			if in != nil {
				id := *in
				if wake, ok := pending[id]; ok {
					s.Delays = append(s.Delays, Delay{id, wake, e.Timestamp, e.Timestamp - wake})
					delete(pending, id)
				} else {
					s.UnmatchedSwitches++
				}
				delete(ambiguous, id)
				if start, ok := off[id]; ok {
					s.OffCPU = append(s.OffCPU, Interval{id, start, e.Timestamp, e.Timestamp - start})
					delete(off, id)
				}
				on[id] = e.Timestamp
				s.Switches[strconv.FormatUint(id, 10)]++
			}
		case "sched_stat_runtime":
			id := e.PID
			if e.Target != nil && targets[*e.Target] {
				id = *e.Target
			}
			if targets[id] && e.Runtime != nil {
				s.Runtime = append(s.Runtime, RuntimeSample{id, e.Timestamp, *e.Runtime})
			}
		case "throttle_cfs_rq", "throttle_cfs_rq_work", "unthrottle_cfs_rq":
			id := e.PID
			if e.Target != nil && targets[*e.Target] {
				id = *e.Target
			}
			if targets[id] {
				s.Throttle = append(s.Throttle, TimedEvent{id, e.Kind, e.Timestamp})
			}
		}
	}
	s.PendingWakeups = uint64(len(pending)) + uint64(len(ambiguous))
	return s, nil
}
