package collector

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

// Quality records observed collector capabilities and event loss. Missing
// reporting is distinct from a measured zero loss count.
type Quality struct {
	Capabilities map[string]bool
	Events       map[string]bool
	Loss         *uint64
}

func (q Quality) ValidateTrace() error {
	for _, cap := range []string{"BPF", "PERFMON"} {
		if !q.Capabilities[cap] {
			return fmt.Errorf("missing capability %s", cap)
		}
	}

	for _, event := range []string{"sched_wakeup", "sched_wakeup_new", "sched_switch", "sched_migrate_task"} {
		if !q.Events[event] {
			return fmt.Errorf("missing event %s", event)
		}
	}

	if q.Loss == nil {
		return errors.New("event loss unknown")
	}

	if *q.Loss != 0 {
		return fmt.Errorf("lost %d events", *q.Loss)
	}

	return nil
}

type QuotaDelta struct {
	UsageUsec, Periods, ThrottledPeriods, ThrottledUsec uint64
	ThrottledPeriodRatio                                float64
}

func ReduceQuota(before, after tuning.CPUStat) (QuotaDelta, error) {
	var out QuotaDelta

	names := []string{"usage_usec", "nr_periods", "nr_throttled", "throttled_usec"}

	values := make([]uint64, len(names))
	for i, name := range names {
		b, bok := before[name]

		a, aok := after[name]
		if !bok || !aok {
			return out, fmt.Errorf("missing counter %s", name)
		}

		if a < b {
			return out, fmt.Errorf("counter %s reset", name)
		}

		values[i] = a - b
	}

	if values[1] == 0 {
		return out, errors.New("no quota periods observed")
	}

	out = QuotaDelta{values[0], values[1], values[2], values[3], float64(values[2]) / float64(values[1])}

	return out, nil
}

// Provenance binds measured workload artifacts and runtime settings to a cell.
type Provenance struct {
	Workload, BinarySHA256, ImageDigest, Compiler string
	CompilerFlags                                 []string
	CPUSet, RuntimeSettings                       string
}

var sha = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (p Provenance) Validate() error {
	if p.Workload == "" || p.CPUSet == "" || p.RuntimeSettings == "" {
		return errors.New("missing workload runtime provenance")
	}

	if p.BinarySHA256 == "" && p.ImageDigest == "" {
		return errors.New("missing workload digest")
	}

	return validateProbeProvenance(p)
}

func validateProbeProvenance(p Provenance) error {
	if p.BinarySHA256 != "" && !sha.MatchString(p.BinarySHA256) {
		return errors.New("invalid binary digest")
	}

	if p.ImageDigest != "" &&
		(len(p.ImageDigest) != 71 || p.ImageDigest[:7] != "sha256:" || !sha.MatchString(p.ImageDigest[7:])) {
		return errors.New("invalid image digest")
	}

	if p.BinarySHA256 != "" && p.Compiler == "" {
		return errors.New("missing compiler provenance")
	}

	return nil
}
