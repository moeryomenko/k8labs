package phase8

import "testing"

func TestSLODistinguishesServiceBreachFromInvalidMeasurement(t *testing.T) {
	value := func(v float64) *float64 { return &v }
	s := SLO{MaxP99LatencyMS: 100, MinThroughputRPS: 45, MaxErrorRatio: .01, MinAvailabilityRatio: .99}

	o := Observation{
		P50LatencyMS:         value(10),
		P99LatencyMS:         value(90),
		ThroughputRPS:        value(50),
		ErrorRatio:           value(0),
		AvailabilityRatio:    value(1),
		CPUUsageMillicores:   value(500),
		ThrottledMSPerSecond: value(0),
		CompletedRequests:    100,
		LoadgenValid:         true,
	}
	if got, err := EvaluateSLO(o, s); err != nil || got != MeetsSLO {
		t.Fatalf("passing: %s %v", got, err)
	}

	o.P99LatencyMS = value(101)
	if got, _ := EvaluateSLO(o, s); got != BreachesSLO {
		t.Fatalf("slow: %s", got)
	}

	o.P99LatencyMS = nil
	if got, _ := EvaluateSLO(o, s); got != Invalid {
		t.Fatalf("missing: %s", got)
	}

	o.LoadgenValid = false
	o.TargetReached = true

	o.LoadgenInvalidReason = "60 of 100 requests failed; overload"
	if got, _ := EvaluateSLO(o, s); got != BreachesSLO {
		t.Fatalf("service errors: %s", got)
	}

	o.TargetReached = false
	if got, _ := EvaluateSLO(o, s); got != Invalid {
		t.Fatalf("unreached target: %s", got)
	}
}
