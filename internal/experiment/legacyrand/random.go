// Package legacyrand reproduces CPython integer-seeded MT19937 draws.
package legacyrand

// Random is a deterministic stateful generator; callers must serialize use.
type Random struct {
	state [624]uint32
	index int
}

// New initializes the generator from an unsigned integer seed.
func New(seed uint64) *Random {
	r := &Random{index: 624}

	r.state[0] = 19650218
	for i := 1; i < 624; i++ {
		r.state[i] = 1812433253*(r.state[i-1]^(r.state[i-1]>>30)) + uint32(i)
	}

	keys := []uint32{uint32(seed & 0xffffffff)}
	if seed>>32 != 0 {
		keys = append(keys, uint32(seed>>32))
	}

	i, j := 1, 0
	for k := 624; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1664525)) + keys[j] + uint32(j)
		i++
		j++

		if i >= 624 {
			r.state[0] = r.state[623]
			i = 1
		}

		if j >= len(keys) {
			j = 0
		}
	}

	for k := 623; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1566083941)) - uint32(i)

		i++
		if i >= 624 {
			r.state[0] = r.state[623]
			i = 1
		}
	}

	r.state[0] = 0x80000000

	return r
}

// Next32 returns the next 32 random bits.
func (r *Random) Next32() uint32 {
	if r.index >= 624 {
		for i := range 624 {
			y := (r.state[i] & 0x80000000) | (r.state[(i+1)%624] & 0x7fffffff)

			r.state[i] = r.state[(i+397)%624] ^ (y >> 1)
			if y&1 != 0 {
				r.state[i] ^= 0x9908b0df
			}
		}

		r.index = 0
	}

	y := r.state[r.index]
	r.index++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18

	return y
}

// Below returns a value in [0,n). It panics unless 0 < n <= 2^32-1.
func (r *Random) Below(n int) int {
	if n <= 0 || uint64(n) > 1<<32-1 {
		panic("legacyrand: invalid bound")
	}

	bits := 0
	for x := n; x > 0; x >>= 1 {
		bits++
	}

	for {
		v := int(r.Next32() >> uint(32-bits))
		if v < n {
			return v
		}
	}
}

// Shuffle performs the CPython integer-seeded Fisher-Yates permutation.
func (r *Random) Shuffle(n int, swap func(i, j int)) {
	if n < 0 || uint64(n) > 1<<32-1 {
		panic("legacyrand: invalid length")
	}

	for i := n - 1; i > 0; i-- {
		j := r.Below(i + 1)
		swap(i, j)
	}
}

// SeedMagnitude matches CPython integer seed handling, including MinInt64.
func SeedMagnitude(seed int64) uint64 {
	if seed >= 0 {
		return uint64(seed)
	}

	return uint64(-(seed + 1)) + 1 // #nosec G115 -- seed is negative, so the intermediate is nonnegative and fits.
}
