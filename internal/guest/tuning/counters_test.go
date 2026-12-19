package tuning

import (
	"strings"
	"testing"
)

func TestCPUStatDeltaRejectsResetAndMissing(t *testing.T) {
	before, err := ReadCPUStat(strings.NewReader("usage_usec 10\nuser_usec 6\nsystem_usec 4\nnr_throttled 2\n"))
	if err != nil {
		t.Fatal(err)
	}

	after, err := ReadCPUStat(strings.NewReader("usage_usec 25\nuser_usec 16\nsystem_usec 9\nnr_throttled 3\n"))
	if err != nil {
		t.Fatal(err)
	}

	delta, err := CPUStatDelta(before, after)
	if err != nil || delta["usage_usec"] != 15 || delta["nr_throttled"] != 1 {
		t.Fatalf("delta=%v err=%v", delta, err)
	}

	after["usage_usec"] = 0
	if _, err = CPUStatDelta(before, after); err == nil {
		t.Fatal("counter reset accepted")
	}

	if _, err = ReadCPUStat(strings.NewReader("usage_usec 1\nusage_usec 2\n")); err == nil {
		t.Fatal("duplicate accepted")
	}
}
