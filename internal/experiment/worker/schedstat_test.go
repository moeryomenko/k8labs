package worker

import (
	"strings"
	"testing"
)

func TestSchedulerCounters(t *testing.T) {
	before, err := ParseSchedulerCounters(
		strings.NewReader("x : 3\nse.nr_migrations : 4\nnr_migrations_cpu_non_preferred : 2\n"),
	)
	if err != nil {
		t.Fatal(err)
	}

	after := SchedulerCounters{9, 3}
	if d, err := SchedulerDelta(before, after); err != nil || d != (SchedulerCounters{5, 1}) {
		t.Fatalf("delta %v %v", d, err)
	}

	if _, err := SchedulerDelta(after, before); err == nil {
		t.Fatal("reset accepted")
	}

	for _, bad := range []string{"se.nr_migrations:1\n", "se.nr_migrations:bad\nse.nr_migrations:1\nnr_migrations_cpu_non_preferred:0\n", "se.nr_migrations:1\nse.nr_migrations:2\nnr_migrations_cpu_non_preferred:0\n", strings.Repeat("x", 1<<20+1)} {
		if _, err := ParseSchedulerCounters(strings.NewReader(bad)); err == nil {
			t.Fatalf("accepted malformed counter")
		}
	}
}
