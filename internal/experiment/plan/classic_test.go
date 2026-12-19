package plan

import (
	"encoding/json"
	"testing"

	"github.com/moeryomenko/k8labs/experiments/catalog"
)

func TestClassicBalancedCycle(t *testing.T) {
	b, e := CompileWithRegistry(catalog.Builtins(), "linux-sched/classic/http", modePreview, 17, nil)
	if e != nil {
		t.Fatal(e)
	}

	var p FactorialPreview
	if e = json.Unmarshal(b, &p); e != nil {
		t.Fatal(e)
	}

	if p.Executable || len(p.Blocks) != 3 {
		t.Fatal("invalid preview")
	}

	positions := map[string]map[int]bool{}

	for _, block := range p.Blocks {
		for i, c := range block.OrderedCells {
			arm := c.Factors[schedulerLabel]
			if positions[arm] == nil {
				positions[arm] = map[int]bool{}
			}

			positions[arm][i] = true
		}
	}

	if len(positions) != 3 {
		t.Fatal("missing arms")
	}

	for _, seen := range positions {
		if len(seen) != 3 {
			t.Fatal("unbalanced positions")
		}
	}
}
