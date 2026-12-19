package analysis

import "testing"

func TestPythonRandom(t *testing.T) {
	r := newPythonRandom(20261015)

	want := []int{1, 1, 3, 3, 0, 0, 0, 4, 1, 4, 3, 3, 4, 5, 5, 5, 5, 5, 3, 1}
	for _, v := range want {
		if got := r.below(6); got != v {
			t.Fatalf("got %d want %d", got, v)
		}
	}
}
