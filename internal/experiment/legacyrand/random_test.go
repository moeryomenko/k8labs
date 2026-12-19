package legacyrand

import "testing"

func TestCPythonIntegerSeedStreams(t *testing.T) {
	for _, tc := range []struct {
		seed uint64
		want [3]uint32
	}{{0, [3]uint32{3626764237, 1654615998, 3255389356}}, {4294967297, [3]uint32{991850117, 2151679444, 2200792185}}, {^uint64(0), [3]uint32{93740670, 1068495656, 1452108352}}} {
		r := New(tc.seed)
		for i, w := range tc.want {
			if got := r.Next32(); got != w {
				t.Fatalf("seed %d draw %d: %d != %d", tc.seed, i, got, w)
			}
		}
	}
}

func TestInvalidBoundsPanic(t *testing.T) {
	for _, n := range []int{0, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("bound %d accepted", n)
				}
			}()

			New(1).Below(n)
		}()
	}
}

func TestSeedMagnitudeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		seed int64
		want uint64
	}{
		{0, 0}, {-1, 1}, {1, 1}, {-1 << 63, 1 << 63}, {1<<63 - 1, 1<<63 - 1},
	} {
		if got := SeedMagnitude(tc.seed); got != tc.want {
			t.Errorf("SeedMagnitude(%d) = %d, want %d", tc.seed, got, tc.want)
		}
	}
}
