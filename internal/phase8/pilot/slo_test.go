package pilot

import (
	"math"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

func number(n float64) *float64 { return &n }
func healthy() Observation {
	return Observation{
		P50LatencyMS:         number(5),
		P99LatencyMS:         number(40),
		ThroughputRPS:        number(50),
		ErrorRatio:           number(0),
		AvailabilityRatio:    number(1),
		CPUUsageMillicores:   number(120),
		ThrottledMSPerSecond: number(0),
		CompletedRequests:    3000,
		LoadgenValid:         true,
	}
}

func TestVerdict(t *testing.T) {
	slo := SLO{100, 47.5, 0, .99}

	for _, tc := range []struct {
		name   string
		edit   func(*Observation)
		want   phase8.Outcome
		reason string
	}{
		{"healthy", func(*Observation) {}, phase8.MeetsSLO, "met"},
		{"latency", func(o *Observation) { o.P99LatencyMS = number(161) }, phase8.BreachesSLO, "p99"},
		{"throughput", func(o *Observation) { o.ThroughputRPS = number(30) }, phase8.BreachesSLO, "throughput"},
		{"error", func(o *Observation) { o.ErrorRatio = number(.01) }, phase8.BreachesSLO, "error ratio"},
		{"availability", func(o *Observation) { o.AvailabilityRatio = number(.95) }, phase8.BreachesSLO, "availability"},
		{"missing", func(o *Observation) { o.ThrottledMSPerSecond = nil }, phase8.Invalid, "throttled_ms_per_second"},
		{"nan", func(o *Observation) { o.P99LatencyMS = number(math.NaN()) }, phase8.Invalid, p99LatencyMetric},
		{"no requests", func(o *Observation) { o.CompletedRequests = 0 }, phase8.Invalid, "no requests"},
		{"generator", func(o *Observation) { o.LoadgenValid = false; o.LoadgenInvalidReason = "scheduler fell behind" }, phase8.Invalid, "fell behind"},
		{"unknown target", func(o *Observation) { o.LoadgenValid = false; o.LoadgenInvalidReason = "900 of 1000 requests failed" }, phase8.Invalid, "load generator"},
		{"reached target", func(o *Observation) {
			o.LoadgenValid = false
			o.LoadgenInvalidReason = "900 of 1000 requests failed"
			b := true
			o.TargetReached = &b
		}, phase8.BreachesSLO, "90.0%"},
		{"zero denominator", func(o *Observation) {
			o.LoadgenValid = false
			o.LoadgenInvalidReason = "900 of 0 requests failed"
			b := true
			o.TargetReached = &b
		}, phase8.Invalid, "load generator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := healthy()
			tc.edit(&o)

			got, reason, err := Verdict(o, slo, nil, .5)
			if err != nil || got != tc.want || !strings.Contains(reason, tc.reason) {
				t.Fatalf("got %s %q %v", got, reason, err)
			}
		})
	}

	if _, _, err := Verdict(healthy(), slo, nil, 1.5); err == nil {
		t.Fatal("accepted bad threshold")
	}

	if _, _, err := Verdict(healthy(), slo, []string{"unknown"}, .5); err == nil {
		t.Fatal("accepted unknown field")
	}
}
