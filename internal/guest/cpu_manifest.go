package guest

import (
	"encoding/hex"
	"errors"
	"time"
)

// CPUManifest describes only the existing cpu_burn workload; it cannot encode
// arbitrary executable snippets or command lines. All workers share one start
// barrier and the block expires at the declared absolute deadline.
type CPUManifest struct {
	BinarySHA256 string      `json:"binary_sha256"`
	Workers      []CPUWorker `json:"workers"`
	Expires      time.Time   `json:"expires"`
}
type CPUWorker struct {
	Threads        int   `json:"threads"`
	DurationMillis int64 `json:"duration_ms"`
}

func (m CPUManifest) Validate(now time.Time) error {
	b, err := hex.DecodeString(m.BinarySHA256)
	if err != nil || len(b) != 32 || hex.EncodeToString(b) != m.BinarySHA256 {
		return errors.New("invalid workload digest")
	}

	if len(m.Workers) == 0 || len(m.Workers) > 32 || m.Expires.IsZero() || !m.Expires.After(now) {
		return errors.New("invalid block expiry or worker count")
	}

	return validateWorkers(m)
}

func validateWorkers(m CPUManifest) error {
	total := 0
	for _, w := range m.Workers {
		total += w.Threads
		if w.Threads < 1 || w.Threads > 256 || w.DurationMillis < 1 || w.DurationMillis > 3600000 {
			return errors.New("invalid worker limits")
		}
	}

	if total > 256 {
		return errors.New("worker thread budget exceeded")
	}

	return nil
}
