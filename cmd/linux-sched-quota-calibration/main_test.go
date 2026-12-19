package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func TestCalibration(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want float64
	}{{halfCPU, 500}, {"1", 1000}} {
		got, err := quantity(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("%s %v %v", tc.in, got, err)
		}
	}

	var out bytes.Buffer
	if err := run([]string{"--current", "1", "--observed", "0.04", "--floor", halfCPU}, &out); err != nil ||
		out.String() != "900m\n" {
		t.Fatalf("%s %v", out.String(), err)
	}

	if err := run([]string{"--current", halfCPU, "--observed", "0.04", "--floor", halfCPU}, &out); err == nil ||
		!strings.Contains(err.Error(), "request floor") {
		t.Fatal(err)
	}

	for _, v := range []float64{math.NaN(), math.Inf(1), -1, 2} {
		if _, err := next("1", v, .1, .9); err == nil {
			t.Fatalf("accepted %v", v)
		}
	}
}
