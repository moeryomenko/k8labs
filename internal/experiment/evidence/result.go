package evidence

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

// ValidatePlacement checks structural evidence, not the performance verdict.
func ValidatePlacement(raw []byte) error {
	var r placement.Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}

	if !r.Simulated || r.Bound != 12 || r.Rejected != 3 || len(r.Latencies) != 12 {
		return fmt.Errorf("expected simulated 12 bound and 3 rejected with 12 latency records")
	}

	seen := map[string]bool{}
	for _, l := range r.Latencies {
		if invalidPlacementLatency(seen, l) {
			return fmt.Errorf("invalid or duplicate latency UID")
		}

		seen[l.UID] = true
	}

	return nil
}

func invalidPlacementLatency(seen map[string]bool, l placement.Latency) bool {
	return l.UID == "" || seen[l.UID] || l.Created.IsZero() || l.Scheduled.IsZero() || l.Scheduled.Before(l.Created) ||
		l.Milliseconds != l.Scheduled.Sub(l.Created).Milliseconds() ||
		l.Source != "kubernetes pod timestamps" ||
		l.Precision != "1s" ||
		l.Censored != (l.Scheduled.Sub(l.Created) < time.Second)
}

// ValidatePlacementForFixture binds stable UID and creation timestamps to
// the supplied synthetic fixture while allowing measured scheduling to vary.
func ValidatePlacementForFixture(raw, fixture []byte) error {
	if err := ValidatePlacement(raw); err != nil {
		return err
	}

	want, err := placement.Replay(context.Background(), fixture)
	if err != nil {
		return err
	}

	var got placement.Result
	if err := json.Unmarshal(raw, &got); err != nil {
		return err
	}

	created := make(map[string]time.Time, len(want.Latencies))
	for _, latency := range want.Latencies {
		created[latency.UID] = latency.Created
	}

	for _, latency := range got.Latencies {
		expected, ok := created[latency.UID]
		if !ok || !latency.Created.Equal(expected) {
			return fmt.Errorf("latency identity differs from fixture")
		}
	}

	return nil
}
