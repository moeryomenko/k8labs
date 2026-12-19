package plan

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/moeryomenko/k8labs/experiments/catalog"
)

func TestS01QuotaPreviewPairsPoliciesAndIsNotExecutable(t *testing.T) {
	p := catalog.QuotaHTTP()

	a, err := CompileFactorial(p, 20261015)
	if err != nil {
		t.Fatal(err)
	}

	b, err := CompileFactorial(p, 20261015)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("unstable order", err)
	}

	var d FactorialPreview
	if err = json.Unmarshal(a, &d); err != nil {
		t.Fatal(err)
	}

	if d.Executable || len(d.Blocks) != 12 || len(d.Blocks[0].OrderedCells) != 12 {
		t.Fatalf("invalid preview: %+v", d)
	}

	cells := d.Blocks[0].OrderedCells
	for i := 0; i < len(cells); i += 2 {
		if cells[i].Factors[schedulerLabel] != cells[i+1].Factors[schedulerLabel] ||
			cells[i].Factors["policy"] != "unlimited" ||
			cells[i+1].Factors["policy"] != "limited" ||
			cells[i].ObserverDirectory == cells[i+1].ObserverDirectory {
			t.Fatal("invalid pair")
		}
	}

	p.Factors[0].Values = append(p.Factors[0].Values, p.Factors[0].Values[0])
	if _, err = CompileFactorial(p, 1); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestRegisteredProtocolCompilesWithoutDispatchChanges(t *testing.T) {
	r := catalog.NewRegistry()
	p := catalog.QuotaHTTP()
	p.ID = "test/extension"

	p.Factors[0].Values = []string{"control", "new-arm"}
	if err := r.Register(p); err != nil {
		t.Fatal(err)
	}

	b, err := CompileWithRegistry(r, "test/extension", modePreview, 1, nil)
	if err != nil {
		t.Fatal(err)
	}

	var d FactorialPreview
	if err = json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}

	if len(d.Blocks) != 12 || len(d.Blocks[0].OrderedCells) != 4 {
		t.Fatal("wrong cell count")
	}
}

func TestQuotaRotationBalancesArmPositions(t *testing.T) {
	b, err := CompileFactorial(catalog.QuotaHTTP(), 17)
	if err != nil {
		t.Fatal(err)
	}

	var p FactorialPreview
	if err = json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}

	counts := map[string]map[int]int{}

	for _, block := range p.Blocks {
		for i := 0; i < len(block.OrderedCells); i += 2 {
			arm := block.OrderedCells[i].Factors[schedulerLabel]
			if counts[arm] == nil {
				counts[arm] = map[int]int{}
			}

			counts[arm][i/2]++
		}
	}

	for _, positions := range counts {
		if len(positions) != 6 {
			t.Fatal("missing arm position")
		}

		for _, n := range positions {
			if n != 2 {
				t.Fatal("unbalanced rotation")
			}
		}
	}
}
