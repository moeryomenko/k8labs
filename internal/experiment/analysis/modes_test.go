package analysis

import (
	"math"
	"testing"
)

func TestModesNestedSharesDoNotDoubleCount(t *testing.T) {
	rows := make([]ModeRow, 0, 8)
	for _, mode := range []string{"smp", "max"} {
		rows = append(
			rows,
			ModeRow{Scenario: valueQosNested, Mode: mode, Repetition: 1, Group: "guaranteed", Kind: "parent", UsageUS: 100},
			ModeRow{Scenario: valueQosNested, Mode: mode, Repetition: 1, Group: modeBurstable, Kind: "parent", UsageUS: 300},
			ModeRow{
				Scenario:   valueQosNested,
				Mode:       mode,
				Repetition: 1,
				Group:      "a",
				Kind:       childLabel,
				Parent:     modeBurstable,
				UsageUS:    100,
			},
			ModeRow{
				Scenario:   valueQosNested,
				Mode:       mode,
				Repetition: 1,
				Group:      "b",
				Kind:       childLabel,
				Parent:     modeBurstable,
				UsageUS:    200,
			},
		)
	}

	result, e := ModeShares(rows)
	if e != nil {
		t.Fatal(e)
	}

	for _, r := range result {
		if r.Group == "guaranteed" && math.Abs(r.Share-.25) > 1e-12 {
			t.Fatal("parents double counted")
		}

		if r.Group == "a" && math.Abs(r.Share-1.0/3) > 1e-12 {
			t.Fatal("child share wrong")
		}

		if r.RelativeToSMP == nil || math.Abs(*r.RelativeToSMP-1) > 1e-12 {
			t.Fatal("baseline ratio wrong")
		}
	}

	if _, e = ModeShares(rows[4:]); e == nil {
		t.Fatal("missing baseline accepted")
	}
}
