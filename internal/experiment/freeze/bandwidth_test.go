package freeze

import "testing"

func TestS02BandwidthRequiresProbeFlagAndReadback(t *testing.T) {
	yes, no := true, false
	quota, period := int64(50000), int64(100000)

	evidence := []BandwidthEvidence{
		{
			Scheduler:      "scx_lavd",
			ProbeSupported: &yes,
			FlagEnabled:    &yes,
			QuotaUS:        &quota,
			PeriodUS:       &period,
			Source:         "cgroup",
		},
		{
			Scheduler:      "scx_mavd",
			ProbeSupported: &yes,
			FlagEnabled:    &yes,
			QuotaUS:        &quota,
			PeriodUS:       &period,
			Source:         "cgroup",
		},
	}
	if err := ValidateBandwidth(evidence, 500); err != nil {
		t.Fatal(err)
	}

	for _, mutate := range []func([]BandwidthEvidence){
		func(e []BandwidthEvidence) { e[0].FlagEnabled = nil },
		func(e []BandwidthEvidence) { e[1].ProbeSupported = &no },
		func(e []BandwidthEvidence) { e[1].QuotaUS = nil },
		func(e []BandwidthEvidence) { value := int64(49000); e[0].QuotaUS = &value },
	} {
		bad := append([]BandwidthEvidence(nil), evidence...)
		mutate(bad)

		if ValidateBandwidth(bad, 500) == nil {
			t.Fatal("invalid bandwidth evidence accepted")
		}
	}
}
