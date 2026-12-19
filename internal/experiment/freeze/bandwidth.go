package freeze

import (
	"errors"
	"fmt"
	"math/big"
)

// BandwidthEvidence records explicit probe, launch flag and cgroup readback.
type BandwidthEvidence struct {
	Scheduler      string `json:"scheduler"`
	ProbeSupported *bool  `json:"probe_supported"`
	FlagEnabled    *bool  `json:"flag_enabled"`
	QuotaUS        *int64 `json:"quota_us"`
	PeriodUS       *int64 `json:"period_us"`
	Source         string `json:"source"`
}

// ValidateBandwidth requires the two bandwidth-capable sched_ext arms to have
// explicit positive observations matching the frozen millicore quota.
func ValidateBandwidth(evidence []BandwidthEvidence, millicores int64) error {
	if millicores <= 0 {
		return errors.New("missing frozen CPU quota")
	}

	seen := make(map[string]bool)

	for _, e := range evidence {
		if e.Scheduler != "scx_lavd" && e.Scheduler != "scx_mavd" {
			return fmt.Errorf("unexpected bandwidth arm %q", e.Scheduler)
		}

		if invalidBandwidthProbe(seen, e) {
			return fmt.Errorf("incomplete bandwidth evidence for %s", e.Scheduler)
		}

		left := new(big.Int).Mul(big.NewInt(*e.QuotaUS), big.NewInt(1000))

		right := new(big.Int).Mul(big.NewInt(*e.PeriodUS), big.NewInt(millicores))
		if left.Cmp(right) != 0 {
			return fmt.Errorf("bandwidth readback differs for %s", e.Scheduler)
		}

		seen[e.Scheduler] = true
	}

	if len(seen) != 2 {
		return errors.New("missing required bandwidth arm")
	}

	return nil
}

func invalidBandwidthProbe(seen map[string]bool, e BandwidthEvidence) bool {
	return seen[e.Scheduler] || e.ProbeSupported == nil || !*e.ProbeSupported || e.FlagEnabled == nil || !*e.FlagEnabled ||
		e.QuotaUS == nil ||
		e.PeriodUS == nil ||
		*e.QuotaUS <= 0 ||
		*e.PeriodUS <= 0 ||
		e.Source == ""
}
