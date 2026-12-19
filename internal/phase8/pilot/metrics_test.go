package pilot

import "testing"

func TestCgroupMetrics(t *testing.T) {
	b, err := ParseCPUStat("usage_usec 100\nnr_periods 1\nnr_throttled 1\nthrottled_usec 10\nother 1\n", 1)
	if err != nil {
		t.Fatal(err)
	}

	a, err := ParseCPUStat("usage_usec 2000100\nnr_periods 3\nnr_throttled 2\nthrottled_usec 1000010\n", 3)
	if err != nil {
		t.Fatal(err)
	}

	m, err := DeriveCPUMetrics(b, a, 500)
	if err != nil || m.CPUUsageMillicores != 1000 || m.ThrottledMSPerSecond != 500 || m.ThrottleRatio != .5 ||
		m.Periods != 2 ||
		m.PeriodsThrottled != 1 {
		t.Fatalf("%+v %v", m, err)
	}

	if _, err = DeriveCPUMetrics(a, b, 500); err == nil {
		t.Fatal("accepted reversed samples")
	}

	a.ThrottledPeriods = 0
	if _, err = DeriveCPUMetrics(b, a, 500); err == nil {
		t.Fatal("accepted decreasing counter")
	}
}

func TestCPUStatRejectsMissingAndDuplicate(t *testing.T) {
	for _, raw := range []string{"usage_usec 1", "usage_usec 1\nusage_usec 2\n", "usage_usec bogus"} {
		if _, err := ParseCPUStat(raw, 1); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestObservationRetainsReachabilityAndAvailability(t *testing.T) {
	reached := true

	o, err := ObservationFrom(
		LoadReport{Completed: 100, Errors: 10, Valid: false, InvalidReason: "90 of 100 requests failed"},
		CPUMetrics{},
		&reached,
	)
	if err != nil || o.TargetReached == nil || !*o.TargetReached || o.AvailabilityRatio == nil ||
		*o.AvailabilityRatio != .9 {
		t.Fatalf("%+v %v", o, err)
	}

	if _, err = ObservationFrom(LoadReport{Completed: 1, Errors: 2}, CPUMetrics{}, nil); err == nil {
		t.Fatal("accepted impossible request counts")
	}
}
