package cpulimits

import (
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
)

// HistoricalOrder reproduces the legacy integer-seeded ordering of the frozen
// 36-cell design. The returned order is not admission to dispatch a run.
func HistoricalOrder(blocks int, seed int64) ([][]Cell, error) {
	if blocks < 1 || blocks > 10000 {
		return nil, fmt.Errorf("invalid block count")
	}
	magnitude := uint64(seed)
	if seed < 0 {
		magnitude = uint64(-(seed + 1)) + 1
	}
	rng := legacyrand.New(magnitude)
	out := make([][]Cell, blocks)
	for i := range out {
		pool := Cells()
		block := make([]Cell, len(pool))
		for j := range block {
			k := rng.Below(len(pool) - j)
			block[j] = pool[k]
			pool[k] = pool[len(pool)-j-1]
		}
		out[i] = block
	}
	return out, nil
}
