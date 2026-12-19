package kernel

import (
	"reflect"
	"testing"
)

func TestModesAndDeltaMatrices(t *testing.T) {
	m, e := Modes(2, 17)
	if e != nil {
		t.Fatal(e)
	}

	m2, e := Modes(2, 17)
	if e != nil || !reflect.DeepEqual(m, m2) {
		t.Fatal("unstable modes", e)
	}

	for _, b := range m.Blocks {
		if len(b.Cells) != 20 {
			t.Fatal("expected 5 modes x 4 scenarios")
		}

		for _, c := range b.Cells {
			if len(c.Groups) == 0 {
				t.Fatal("missing groups")
			}
		}
	}

	d, e := Delta(2, 17)
	if e != nil {
		t.Fatal(e)
	}

	if len(d.Blocks[0].Cells) != 10 || d.Blocks[0].Cells[0].Arm != "stock" || d.Blocks[1].Cells[0].Arm != "custom" {
		t.Fatal("delta order")
	}

	s, e := Steal(1, 17)
	if e != nil || len(s.Blocks[0].Cells) != 2 || s.Blocks[0].Cells[0].Arm != "custom-nogov" {
		t.Fatal("steal order", e)
	}
}

func TestQoSIsSeparateSanityCheck(t *testing.T) {
	p := QoS(17)
	if p.Executable || !p.Secondary || len(p.Jobs) != 4 {
		t.Fatal("invalid QoS preview")
	}

	if p.Jobs[2].RequestCPU != nil || p.Jobs[2].LimitCPU != nil {
		t.Fatal("best effort resources must be absent")
	}
}
