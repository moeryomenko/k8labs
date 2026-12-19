package scenarios

import (
	"math"
	"strings"
	"testing"
)

func TestModeCatalogAndModel(t *testing.T) {
	if strings.Join(ModeNames(), ",") != "up,smp,concur,max,tasks" {
		t.Fatal("wrong mode set")
	}

	for _, name := range ModeScenarioNames() {
		groups, err := ModeGroups(name)
		if err != nil || len(groups) == 0 {
			t.Fatalf("%s: %v", name, err)
		}

		seen := map[string]bool{}
		for _, g := range groups {
			if g.Name == "" || seen[g.Name] || g.Weight < 1 || g.Threads < 1 {
				t.Fatalf("invalid group %+v", g)
			}

			seen[g.Name] = true
		}

		for _, mode := range ModeNames() {
			shares, err := ExpectedShares(name, mode, 2)
			if err != nil {
				t.Fatal(err)
			}

			if name == modeQuota {
				if shares != nil {
					t.Fatal("quota has modeled share")
				}

				continue
			}

			sum := 0.0
			for _, v := range shares {
				sum += v
			}

			if math.Abs(sum-1) > 1e-12 {
				t.Fatalf("shares %v", shares)
			}
		}
	}

	weighted, err := ExpectedShares("weighted_threads", tasksLabel, 2)
	if err != nil || math.Abs(weighted["w100-t4"]-1.0/3) > 1e-12 {
		t.Fatalf("task shares %v: %v", weighted, err)
	}

	qos, err := ExpectedShares("qos_nested", modeConcur, 2)
	if err != nil || len(qos) != 2 || math.Abs(qos["qos-burstable"]-2.0/3) > 1e-12 {
		t.Fatalf("qos %v: %v", qos, err)
	}

	if _, err = ExpectedShares(modeQuota, "unknown", 2); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestModeCatalogIsIndependentCopyAndParsesState(t *testing.T) {
	a, err := ModeGroups(modeQuota)
	if err != nil {
		t.Fatal(err)
	}

	a[0].Weight = 1

	b, _ := ModeGroups(modeQuota)
	if b[0].Weight != 100 {
		t.Fatal("catalog was mutable")
	}

	const expectedMode = "concur"
	if mode, err := ParseActiveMode("up smp (concur) max tasks"); err != nil || mode != expectedMode {
		t.Fatalf("%s %v", mode, err)
	}

	for _, s := range []string{"up smp", "(up) (smp)", "(fifo)"} {
		if _, err := ParseActiveMode(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
