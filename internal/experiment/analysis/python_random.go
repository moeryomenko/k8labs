package analysis

import "github.com/moeryomenko/k8labs/internal/experiment/legacyrand"

// pythonRandom retains the historical bootstrap API over the shared stream.
type pythonRandom struct{ random *legacyrand.Random }

func newPythonRandom(seed uint32) *pythonRandom { return &pythonRandom{legacyrand.New(uint64(seed))} }
func (r *pythonRandom) next() uint32            { return r.random.Next32() }
func (r *pythonRandom) below(n int) int         { return r.random.Below(n) }
