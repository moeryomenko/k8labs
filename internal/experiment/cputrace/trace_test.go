package cputrace

import (
	"strings"
	"testing"
)

func TestPairedIntervalsAndNormalizedHeader(t *testing.T) {
	raw := `timestamp,event,cpu,pid,comm,prev_state,next_pid,next_comm,runtime_ns,cgroup_id
100,sched_wakeup,0,77,waker,,123,worker,,1
160,sched_switch,0,77,waker,0,123,worker,,1
210,sched_switch,0,123,worker,0,77,waker,,1
230,sched_wakeup,0,77,waker,,123,worker,,1
260,sched_switch,0,77,waker,0,123,worker,,1
`

	events, err := ParseCSV([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}

	if events[0].Value("ts_ns") != "100" || events[0].Value("target_pid") != "123" {
		t.Fatal("wrong normalization")
	}

	s, err := Summarize(events, []uint64{123})
	if err != nil {
		t.Fatal(err)
	}

	if len(s.Delays) != 2 || s.Delays[0].Delay != 60 || s.Delays[1].Delay != 30 || len(s.OnCPU) != 1 ||
		s.OnCPU[0].Duration != 50 ||
		len(s.OffCPU) != 1 ||
		s.OffCPU[0].Duration != 50 ||
		s.Switches["123"] != 2 {
		t.Fatalf("%+v", s)
	}

	if !strings.Contains(s.Qualification, "unqualified") && !strings.Contains(s.Qualification, "Unqualified") {
		t.Fatal("missing qualification")
	}
}

func TestRejectsMalformedAndAmbiguousTrace(t *testing.T) {
	for _, raw := range []string{"event,ts_ns,pid,pid\nsched_switch,1,1,1\n", "event,ts_ns,pid\nsched_switch,bad,1\n", "event,ts_ns,pid\n\"unterminated"} {
		if _, err := ParseCSV([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}

	events := []Event{
		{Kind: schedWakeupLabel, Timestamp: 100, PID: 1, Target: new(uint64(123))},
		{Kind: "sched_switch", Timestamp: 100, PID: 1, Target: new(uint64(123))},
	}
	if _, err := Summarize(events, []uint64{123}); err == nil {
		t.Fatal("ambiguous timestamp accepted")
	}
}

func TestDuplicateWakeupDoesNotInventLatency(t *testing.T) {
	events := []Event{
		{Kind: schedWakeupLabel, Timestamp: 100, PID: 1, Target: new(uint64(123))},
		{Kind: schedWakeupLabel, Timestamp: 120, PID: 1, Target: new(uint64(123))},
		{Kind: "sched_switch", Timestamp: 160, PID: 1, Target: new(uint64(123))},
	}

	s, err := Summarize(events, []uint64{123})
	if err != nil {
		t.Fatal(err)
	}

	if len(s.Delays) != 0 || s.AmbiguousWakeups != 1 || s.UnmatchedSwitches != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestPerfRows(t *testing.T) {
	lat := `Task | Runtime ms | Switches | Average delay ms | Maximum delay ms |
worker:123 | 2.000 ms | 4 | 0.500 ms | 1.000 ms |
other:999 | 3.000 ms | 5 | 0.600 ms | 1.200 ms |
`
	hist := `1.000000 [001] worker:123 0.100 ms 0.200 ms 0.300 ms
2.000000 [001] other:999 0.400 ms 0.500 ms 0.600 ms
`

	l, err := PerfLatencyRows(lat, map[uint64]bool{123: true})
	if err != nil || len(l) != 1 || l[0].Runtime != 2000000 || l[0].Average != 500000 {
		t.Fatalf("%+v %v", l, err)
	}

	h, err := PerfTimehistRows(hist, map[uint64]bool{123: true})
	if err != nil || len(h) != 1 || h[0].Wait != 100000 || h[0].Delay != 200000 || h[0].Run != 300000 {
		t.Fatalf("%+v %v", h, err)
	}
}
