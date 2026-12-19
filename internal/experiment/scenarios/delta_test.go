package scenarios

import "testing"

func TestDeltaCatalogAndMetricContracts(t *testing.T) {
	all := map[string]map[string]bool{}

	for _, name := range DeltaScenarioNames() {
		groups, err := DeltaGroups(name)
		if err != nil || len(groups) == 0 {
			t.Fatalf("%s: %v", name, err)
		}

		all[name] = map[string]bool{}
		for _, g := range groups {
			if g.Name == "" || all[name][g.Name] || g.Weight < 1 || g.Weight > 10000 || len(g.Workloads) == 0 {
				t.Fatalf("invalid group %+v", g)
			}

			all[name][g.Name] = true
			for _, w := range g.Workloads {
				switch w.Kind {
				case "cpu", "wakeup", "periodic", "churn", "pingpong":
				default:
					t.Fatalf("unknown workload %q", w.Kind)
				}
			}
		}

		control, treatment, err := DeltaContrast(name)
		if err != nil {
			t.Fatal(err)
		}

		if name == stealLabel {
			if control != "custom-nogov" || treatment != "custom-gov" {
				t.Fatal("wrong steal arms")
			}
		} else if control != "stock" || treatment != "custom" {
			t.Fatal("wrong kernel arms")
		}
	}

	for _, name := range DeltaDefaultScenarios() {
		if name == stealLabel {
			t.Fatal("steal in default scenarios")
		}
	}

	metrics, err := DeltaMetrics()
	if err != nil {
		t.Fatal(err)
	}

	quota := false

	for _, m := range metrics {
		groups, ok := all[m.Scenario]
		if !ok || (!groups[m.Group] && m.Group != "system") {
			t.Fatalf("metric points outside catalog: %+v", m)
		}

		switch m.Direction {
		case "lower", "higher", equivalentLabel:
		default:
			t.Fatalf("invalid direction %q", m.Direction)
		}

		switch m.Expected {
		case "", "improve", "regress", equivalentLabel, "descriptive":
		default:
			t.Fatalf("invalid expectation %q", m.Expected)
		}

		if m.Scenario == modeQuota && m.Expected == equivalentLabel {
			quota = true
		}

		if m.Scenario == stealLabel && m.Contrast != "" && m.Contrast != "governor" {
			t.Fatal("wrong steal contrast")
		}
	}

	if !quota {
		t.Fatal("quota equivalence missing")
	}

	groups, _ := DeltaGroups(modeQuota)
	groups[0].Weight = 1

	again, _ := DeltaGroups(modeQuota)
	if again[0].Weight != 100 {
		t.Fatal("catalog mutable")
	}
}
