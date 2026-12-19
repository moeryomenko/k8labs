package cpuhistorical

import (
	"math"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestHistoricalPlans(t *testing.T) {
	for name, count := range map[string]int{"phase4": 4, workloadPhase5Nginx: 3, "phase5-stress": 3, "phase6-nginx": 4} {
		p, err := PlanWorkloads(name)
		if err != nil || len(p.Workloads) != count || p.Scope == "" {
			t.Fatalf("%s: %+v %v", name, p, err)
		}
	}

	if _, err := PlanWorkloads("unknown"); err == nil {
		t.Fatal("accepted unknown plan")
	}
}

func TestHistoricalManifests(t *testing.T) {
	for _, kind := range []string{"phase4", workloadPhase5Nginx, "phase5-stress", "phase6-nginx"} {
		p, err := PlanWorkloads(kind)
		if err != nil {
			t.Fatal(err)
		}

		for _, w := range p.Workloads {
			text, err := RenderManifest(kind, w.Name)
			if err != nil {
				t.Fatal(err)
			}

			dec := yaml.NewDecoder(strings.NewReader(text))

			var doc map[string]any
			if err = dec.Decode(&doc); err != nil || doc["kind"] != "Pod" || !strings.Contains(text, w.Request) ||
				!strings.Contains(text, w.Limit) {
				t.Fatalf("%s: %v", w.Name, err)
			}

			if kind == workloadPhase5Nginx {
				if err = dec.Decode(&doc); err != nil || doc["kind"] != "Service" {
					t.Fatalf("missing service: %v", err)
				}
			}
		}
	}

	if _, err := RenderManifest("phase4", "unknown"); err == nil {
		t.Fatal("accepted unknown workload")
	}
}

func TestTraceAndPairedCounters(t *testing.T) {
	raw := []byte("timestamp_ns,event,pid,comm\n1000000000,switch,10,app\n2000000000,wakeup,10,app\n")
	before := map[string]uint64{"usage_usec": 10, "throttled_usec": 20, "nr_throttled": 1}
	after := map[string]uint64{"usage_usec": 110, "throttled_usec": 120, "nr_throttled": 2}

	s, err := AnalyzeTrace(raw, before, after)
	if err != nil || s.TotalEvents != 2 || s.DurationSeconds != 1 || s.ThrottledShare == nil || *s.ThrottledShare != .5 {
		t.Fatalf("%+v %v", s, err)
	}

	after["usage_usec"] = 1
	if _, err = AnalyzeTrace(raw, before, after); err == nil {
		t.Fatal("accepted reset")
	}

	if _, err = AnalyzeTrace([]byte("timestamp_ns,event,pid,comm\n2,switch,1,a\n1,wakeup,1,a\n"), before, before); err == nil {
		t.Fatal("accepted reversed events")
	}
}

func TestBPFAndWRK(t *testing.T) {
	s, err := AnalyzeBPFText([]byte("12:00 switches/sec=2\n12:01 switches/sec=4\n"))
	if err != nil || s.Mean != 3 || s.Max != 4 {
		t.Fatalf("%+v %v", s, err)
	}

	if _, err = AnalyzeBPFText([]byte("switches/sec=garbage")); err == nil {
		t.Fatal("accepted invalid sample")
	}

	v, err := ParseWRK(
		[]byte("header\n---WRK_RESULTS_START---\nlatency_p99_us,12000\nrequests,50\n---WRK_RESULTS_END---\n"),
	)
	if err != nil || math.Abs(v["latency_p99_ms"]-12) > 1e-9 {
		t.Fatalf("%v %v", v, err)
	}

	for _, raw := range []string{"missing", "---WRK_RESULTS_START---\nrequests,NaN\n---WRK_RESULTS_END---", "---WRK_RESULTS_START---\nrequests,1\nrequests,2\n---WRK_RESULTS_END---"} {
		if _, err = ParseWRK([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", strings.TrimSpace(raw))
		}
	}
}

func TestStressOutput(t *testing.T) {
	values, err := ParseStress([]byte("stress-ng: metrc: cpu 100 2.00 1.00 0.50 50.00 66.67\n"))
	if err != nil || values["bogo_ops_per_sec_real"] != 50 || values["bogo_ops"] != 100 {
		t.Fatalf("%v %v", values, err)
	}

	if _, err = ParseStress([]byte("not a measurement")); err == nil {
		t.Fatal("accepted missing row")
	}
}
