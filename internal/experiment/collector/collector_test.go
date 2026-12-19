package collector

import (
	"math"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

func TestProcStatTicksAndResets(t *testing.T) {
	b, err := ParseProcStat(strings.NewReader("cpu 10 0 0 10 0 0 0 0 2\ncpu0 10 0 0 10 0 0 0 0 2\nctxt 10\n"))
	if err != nil {
		t.Fatal(err)
	}

	a, err := ParseProcStat(strings.NewReader("cpu 15 0 0 12 0 0 0 3 2\ncpu0 15 0 0 12 0 0 0 3 2\nctxt 12\n"))
	if err != nil {
		t.Fatal(err)
	}

	d, err := ReduceProcStat(b, a)
	if err != nil || d.TotalTicks != 10 || d.StealTicks != 3 || d.StealPctTotal != 30 || d.ContextSwitches != 2 {
		t.Fatalf("%+v %v", d, err)
	}

	if _, err = ReduceProcStat(a, b); err == nil {
		t.Fatal("counter reset accepted")
	}

	delete(a.CPUs, 0)

	if _, err = ReduceProcStat(b, a); err == nil {
		t.Fatal("CPU removal accepted")
	}
}

func TestMalformedAndOversizedInputs(t *testing.T) {
	if _, err := ParseProcStat(strings.NewReader("cpu 1 1 1 1 1 1 1 1\ncpu0 1 1 1 1 1 1 1 1\nctxt 1\n" + strings.Repeat("x", 1<<20))); err == nil {
		t.Fatal("oversized stat accepted")
	}

	if _, err := ParsePressure(strings.NewReader("some avg10=1 avg60=2 avg300=3 total=1\n" + strings.Repeat("x", 65536))); err == nil {
		t.Fatal("oversized pressure accepted")
	}

	for _, v := range []float64{math.NaN(), math.Inf(1), 0, -1} {
		if _, err := ParseMetric("wrk2-p99-ms", "99.000% 1ms", v, 0); err == nil {
			t.Fatalf("duration %v accepted", v)
		}
	}

	for _, text := range []string{"frame=2 elapsed=00:60:00.0", "frame=2 elapsed=00:00:60.0", "frame=2 elapsed=00:00:05.0\nframe=3 elapsed=00:00:04.0"} {
		if _, err := ParseMetric("ffmpeg-fps-window", text, 30, 1); err == nil {
			t.Fatalf("invalid time accepted %q", text)
		}
	}

	if _, err := ParseMetric("pgbench-tps", "tps = 1.2.3", 30, 0); err == nil {
		t.Fatal("malformed number accepted")
	}

	if _, err := ParseMetric("ffmpeg-fps", "frame=1.2", 30, 0); err == nil {
		t.Fatal("malformed frame accepted")
	}
}

func TestMetricSources(t *testing.T) {
	for _, tc := range []struct {
		source, text, unit     string
		duration, warmup, want float64
	}{
		{"wrk2-p99-ms", "  99.000%  2300us\n", "ms", 30, 10, 2.3},
		{"pgbench-tps", "tps = 123.5 (without connection)\n", "transactions/s", 30, 0, 123.5},
		{"stress-ng-bogo", "stress-ng: info: [1] cpu 79119 180.00 330.43 1.0 439.55 238.0\n", "bogo-ops/s", 30, 0, 439.55},
		{"ffmpeg-fps", "frame= 900 fps=30\n", "frames/s", 30, 0, 30},
		{"ffmpeg-fps-window", "frame=100 elapsed=00:00:10.0\nframe=1000 elapsed=00:00:40.0\n", "frames/s", 30, 10, 30},
	} {
		m, err := ParseMetric(tc.source, tc.text, tc.duration, tc.warmup)
		if err != nil || m.Value != tc.want || m.Unit != tc.unit {
			t.Errorf("%s: %+v %v", tc.source, m, err)
		}
	}

	if _, err := ParseMetric("wrk2-p99-ms", "tps = 42", 30, 0); err == nil {
		t.Fatal("wrong source accepted")
	}

	if _, err := ParseMetric("ffmpeg-fps-window", "frame=100 elapsed=00:00:10.0\nframe=99 elapsed=00:00:20.0\n", 10, 10); err == nil {
		t.Fatal("reset accepted")
	}
}

func TestQuotaAndQuality(t *testing.T) {
	b := tuning.CPUStat{"usage_usec": 10, "nr_periods": 2, "nr_throttled": 1, "throttled_usec": 3}
	a := tuning.CPUStat{"usage_usec": 30, "nr_periods": 6, "nr_throttled": 3, "throttled_usec": 8}

	d, err := ReduceQuota(b, a)
	if err != nil || d.ThrottledPeriodRatio != 0.5 || d.UsageUsec != 20 {
		t.Fatalf("%+v %v", d, err)
	}

	a["nr_periods"] = 1
	if _, err = ReduceQuota(b, a); err == nil {
		t.Fatal("reset accepted")
	}

	z := uint64(0)

	q := Quality{
		Capabilities: map[string]bool{"BPF": true, "PERFMON": true},
		Events: map[string]bool{
			"sched_wakeup":       true,
			"sched_wakeup_new":   true,
			"sched_switch":       true,
			"sched_migrate_task": true,
		},
		Loss: &z,
	}
	if err = q.ValidateTrace(); err != nil {
		t.Fatal(err)
	}

	q.Loss = nil
	if q.ValidateTrace() == nil {
		t.Fatal("unknown loss accepted")
	}

	q.Loss = &z
	z = 1

	if q.ValidateTrace() == nil {
		t.Fatal("loss accepted")
	}

	z = 0

	delete(q.Events, "sched_switch")

	if q.ValidateTrace() == nil {
		t.Fatal("missing event accepted")
	}
}

func TestProvenance(t *testing.T) {
	p := Provenance{
		Workload:        "cpu_burn",
		BinarySHA256:    strings.Repeat("a", 64),
		Compiler:        "cc",
		CPUSet:          "0-1",
		RuntimeSettings: "threads=2",
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}

	p.BinarySHA256 = "bad"
	if p.Validate() == nil {
		t.Fatal("invalid digest accepted")
	}
}

func TestPressure(t *testing.T) {
	b, err := ParsePressure(
		strings.NewReader(
			"some avg10=1.00 avg60=2.00 avg300=3.00 total=20\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=2\n",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	a, err := ParsePressure(
		strings.NewReader(
			"some avg10=1.00 avg60=2.00 avg300=3.00 total=30\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=3\n",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	some, full, err := PressureDelta(b, a)
	if err != nil || some != 10 || full == nil || *full != 1 {
		t.Fatalf("%d %v %v", some, full, err)
	}

	if _, _, err = PressureDelta(a, b); err == nil {
		t.Fatal("reset accepted")
	}
}

func TestTrace(t *testing.T) {
	z := uint64(0)
	q := Quality{
		Capabilities: map[string]bool{"BPF": true, "PERFMON": true},
		Events: map[string]bool{
			"sched_wakeup":       true,
			"sched_wakeup_new":   true,
			"sched_switch":       true,
			"sched_migrate_task": true,
		},
		Loss: &z,
	}
	text := "ts_ns,cpu,pid,comm,event,target_pid,target_comm,prio\n10,0,1,foo,sched_wakeup,42,work,120\n15,1,1,foo,sched_migrate_task,42,work,120\n30,1,1,foo,sched_switch,42,work,120\n"

	r, err := ReduceTrace(strings.NewReader(text), map[uint64]bool{42: true}, q)
	if err != nil || len(r.LatencyNS) != 1 || r.LatencyNS[0] != 20 || r.Migrations != 1 {
		t.Fatalf("%+v %v", r, err)
	}

	z = 1

	if _, err = ReduceTrace(strings.NewReader(text), map[uint64]bool{42: true}, q); err == nil {
		t.Fatal("lost events accepted")
	}

	z = 0

	if _, err = ReduceTrace(strings.NewReader(strings.Replace(text, "30,1,1,foo,sched_switch", "5,1,1,foo,sched_switch", 1)), map[uint64]bool{42: true}, q); err == nil {
		t.Fatal("reordered timestamps accepted")
	}
}
