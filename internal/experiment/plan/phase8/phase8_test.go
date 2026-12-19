package phase8

import (
	"errors"
	"reflect"
	"testing"
)

func TestBudgetAndFractional(t *testing.T) {
	f := []Factor{{"cpu_millis", []int{250, 500, 1000}}, {"replicas", []int{1, 2}}, {"load_rps", []int{50, 100}}}

	c := Config{Repetitions: 2, Seed: 17, BudgetCap: 8, SecondsPerTrial: 600, CPUMillicoresPerTrial: 500}
	if _, err := Compile(f, c); !errors.Is(err, ErrBudget) {
		t.Fatalf("expected budget error, got %v", err)
	}

	c.AllowFractional = true

	p, err := Compile(f, c)
	if err != nil {
		t.Fatal(err)
	}

	if p.FullCells != 12 || p.TotalTrials != 8 || p.Design != "fractional" || p.EstimatedSeconds != 4800 ||
		p.EstimatedCPUMillicoreSeconds != 2400000 ||
		p.Executable {
		t.Fatalf("%+v", p)
	}

	if !reflect.DeepEqual(p.Cells[0], map[string]int{"cpu_millis": 250, "replicas": 1, "load_rps": 50}) {
		t.Fatal("baseline is not first")
	}

	q, err := Compile(f, c)
	if err != nil || !reflect.DeepEqual(p, q) {
		t.Fatal("non-deterministic design", err)
	}
}
