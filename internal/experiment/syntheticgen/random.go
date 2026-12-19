// Package syntheticgen contains deterministic generators for synthetic data only.
package syntheticgen

import (
	"math"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
)

// Random provides CPython-compatible draws and cached Gaussian values.
type Random struct {
	random     *legacyrand.Random
	gaussValue float64
	hasGauss   bool
}

func New(seed uint32) *Random { return New64(uint64(seed)) }

// New64 constructs the integer-seeded CPython MT19937 stream.
func New64(seed uint64) *Random   { return &Random{random: legacyrand.New(seed)} }
func (r *Random) next() uint32    { return r.random.Next32() }
func (r *Random) below(n int) int { return r.random.Below(n) }

// Float64 returns the same 53-bit fraction as CPython random.Random.random.
func (r *Random) Float64() float64 {
	a := uint64(r.next() >> 5)
	b := uint64(r.next() >> 6)

	return float64(a*67108864+b) / 9007199254740992.0
}

// Gauss reproduces the cached CPython Box-Muller stream.
func (r *Random) Gauss(mu, sigma float64) float64 {
	if r.hasGauss {
		r.hasGauss = false
		return mu + r.gaussValue*sigma
	}

	angle := r.Float64() * 2 * math.Pi
	radius := math.Sqrt(-2 * math.Log(1-r.Float64()))
	r.gaussValue = math.Sin(angle) * radius
	r.hasGauss = true

	return mu + math.Cos(angle)*radius*sigma
}

// Shuffle uses CPython rejection-sampling Fisher-Yates order.
func (r *Random) Shuffle(n int, swap func(i, j int)) { r.random.Shuffle(n, swap) }
