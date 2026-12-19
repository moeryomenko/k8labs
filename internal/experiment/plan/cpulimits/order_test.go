package cpulimits_test

import (
	"math"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
)

func TestHistoricalOrderMatchesFrozenPreview(t *testing.T) {
	for _, seed := range []int64{0, 20261024, -17, math.MinInt64} {
		got, err := cpulimits.HistoricalOrder(3, seed)
		if err != nil {
			t.Fatal(err)
		}

		want, err := syntheticgen.LegacyCPUSchedule(3, seed)
		if err != nil {
			t.Fatal(err)
		}

		for b := range got {
			seen := map[string]bool{}
			for i, c := range got[b] {
				if c.ID != want[b][i].ID || seen[c.ID] {
					t.Fatalf("seed %d block %d position %d: %s vs %s", seed, b, i, c.ID, want[b][i].ID)
				}

				seen[c.ID] = true
			}

			if len(seen) != 36 {
				t.Fatal("incomplete block")
			}
		}
	}

	for _, n := range []int{0, 10001} {
		if _, err := cpulimits.HistoricalOrder(n, 1); err == nil {
			t.Fatal("invalid block count accepted")
		}
	}
}
