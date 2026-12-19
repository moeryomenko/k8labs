package campaign

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

func TestPreviewAndBudget(t *testing.T) {
	factors := []Factor{{"cpu", []any{100, 200}}, {"workload", []any{"http", "compute"}}, {"replicas", []any{1, 2}}}
	cfg := phase8.Config{Repetitions: 2, Seed: 7, BudgetCap: 20, SecondsPerTrial: 600, CPUMillicoresPerTrial: 500}

	p, err := Compile(factors, cfg)
	if err != nil {
		t.Fatal(err)
	}

	if p.FullCells != 8 || p.TotalTrials != 16 || p.Preview["estimated_seconds"] != 9600 ||
		p.Ordering != "phase8-sha256/v1" {
		t.Fatalf("%+v", p)
	}

	q, err := Compile(factors, cfg)
	if err != nil || !reflect.DeepEqual(p, q) {
		t.Fatal("preview is not deterministic")
	}

	cfg.BudgetCap = 6
	if _, err = Compile(factors, cfg); !errors.Is(err, phase8.ErrBudget) {
		t.Fatalf("budget: %v", err)
	}

	cfg.AllowFractional = true

	p, err = Compile(factors, cfg)
	if err != nil || p.Design != "fractional" || p.TotalTrials > 6 ||
		!reflect.DeepEqual(p.Cells[0], map[string]any{"cpu": 100, "workload": "http", "replicas": 1}) {
		t.Fatalf("fractional: %+v %v", p, err)
	}
}

func TestRejectDuplicateAndInvalidLevels(t *testing.T) {
	cfg := phase8.Config{Repetitions: 1, BudgetCap: 10, SecondsPerTrial: 1, CPUMillicoresPerTrial: 1}
	for _, levels := range [][]any{{1, json.Number("1.0")}, {true, 1}, {"a", []any{1}}, {json.Number("NaN"), 1}} {
		if _, err := Compile([]Factor{{"x", levels}}, cfg); err == nil {
			t.Fatalf("accepted %v", levels)
		}
	}
}
