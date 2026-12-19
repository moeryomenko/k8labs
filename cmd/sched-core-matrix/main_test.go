package main

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/kernel"
)

func TestHistoricalPlanOrdersAndScenarioDefinitions(t *testing.T) {
	for _, tc := range []struct {
		name, family, arm string
		scenarios, modes  []string
		cooldown          float64
	}{
		{"sched-core-modes", modesLabel, "", []string{"weighted_threads", "qos_nested", quotaLabel, "latency"}, []string{"up", "smp", "concur", "max", "tasks"}, 1},
		{"sched-core-delta", deltaLabel, "custom", []string{"wakeup", "slice", "fairness", quotaLabel, "churn"}, nil, .5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile("../../testdata/migration/reference/plans/" + tc.name + ".json")
			if err != nil {
				t.Fatal(err)
			}

			var fixture struct {
				Plan map[string]any `json:"plan"`
			}
			if err = json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}

			got, err := plan(
				tc.family,
				tc.arm,
				"01",
				"test",
				3,
				8,
				2,
				tc.cooldown,
				20261024,
				tc.scenarios,
				tc.modes,
				10000,
				2,
				"kernel",
				"node",
			)
			if err != nil {
				t.Fatal(err)
			}

			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}

			var parsed map[string]any
			if err = json.Unmarshal(encoded, &parsed); err != nil {
				t.Fatal(err)
			}

			for _, key := range []string{"reps", "scenarios"} {
				if !reflect.DeepEqual(parsed[key], fixture.Plan[key]) {
					t.Fatalf("%s differs from historical fixture", key)
				}
			}

			if parsed["executable"] != false {
				t.Fatal("preview executable")
			}
		})
	}
}

func TestModesMatchTypedPlan(t *testing.T) {
	var expected map[string][]struct {
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Parent   string `json:"parent"`
		Weight   int    `json:"weight"`
		Threads  int    `json:"threads"`
		CPUMax   string `json:"cpu_max"`
		Workload string `json:"workload"`
		Subtree  bool   `json:"subtree"`
	}

	raw, err := modeData()
	if err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}

	p, err := kernel.Modes(1, 17)
	if err != nil {
		t.Fatal(err)
	}

	for _, cell := range p.Blocks[0].Cells {
		want := expected[cell.Scenario]
		if len(want) != len(cell.Groups) {
			t.Fatalf("group count for %s", cell.Scenario)
		}

		for i, g := range cell.Groups {
			w := want[i]
			if g.Name != w.Name || g.Kind != w.Kind || g.Parent != w.Parent || g.Weight != w.Weight || g.Threads != w.Threads ||
				g.CPUMax != w.CPUMax ||
				g.Workload != w.Workload ||
				g.Subtree != w.Subtree {
				t.Fatalf("%s group %d: %+v != %+v", cell.Scenario, i, g, w)
			}
		}
	}
}

func TestDeltaScenarioAndMetricContracts(t *testing.T) {
	var groups map[string][]struct {
		Name      string           `json:"name"`
		Weight    int              `json:"weight"`
		Workloads []map[string]any `json:"workloads"`
	}

	raw, err := deltaData()
	if err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(raw, &groups); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"wakeup", "slice", "fairness", quotaLabel, "churn", stealLabel} {
		list := groups[name]
		if len(list) == 0 {
			t.Fatalf("missing groups for %s", name)
		}

		seen := map[string]bool{}
		for _, g := range list {
			if g.Name == "" || seen[g.Name] || g.Weight < 1 || g.Weight > 10000 || len(g.Workloads) == 0 {
				t.Fatalf("invalid group %+v", g)
			}

			seen[g.Name] = true
		}
	}

	raw, err = os.ReadFile("../../internal/experiment/scenarios/delta-metrics.json")
	if err != nil {
		t.Fatal(err)
	}

	var specs []struct{ Scenario, Group, Direction, Expected, Contrast string }
	if err = json.Unmarshal(raw, &specs); err != nil {
		t.Fatal(err)
	}

	quotaEquivalent := false

	for _, s := range specs {
		list, ok := groups[s.Scenario]
		if !ok {
			t.Fatalf("unknown scenario %s", s.Scenario)
		}

		found := s.Group == "system"
		for _, g := range list {
			found = found || g.Name == s.Group
		}

		if !found {
			t.Fatalf("unknown group %s/%s", s.Scenario, s.Group)
		}

		if s.Direction != "higher" && s.Direction != "lower" && s.Direction != equivalentLabel {
			t.Fatalf("invalid direction %s", s.Direction)
		}

		if s.Expected != "" && s.Expected != "improve" && s.Expected != "regress" && s.Expected != equivalentLabel &&
			s.Expected != "descriptive" {
			t.Fatalf("invalid expectation %s", s.Expected)
		}

		if s.Scenario == quotaLabel && s.Expected == equivalentLabel {
			quotaEquivalent = true
		}

		if s.Scenario == stealLabel && s.Contrast != "" && s.Contrast != "governor" {
			t.Fatal("wrong steal contrast")
		}
	}

	if !quotaEquivalent {
		t.Fatal("quota equivalence control missing")
	}
}

func TestPlanRejectsInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		family, arm string
		duration    float64
		scenarios   []string
	}{{modesLabel, "", math.NaN(), []string{quotaLabel}}, {deltaLabel, "stock", 8, []string{stealLabel}}, {modesLabel, "", 8, []string{"unknown"}}} {
		if _, err := plan(tc.family, tc.arm, "", "test", 1, tc.duration, 2, 1, 1, tc.scenarios, []string{"smp"}, 100, 2, "kernel", "node"); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
}
