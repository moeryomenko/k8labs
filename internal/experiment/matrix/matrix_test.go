package matrix

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
)

func request(t *testing.T) Request {
	t.Helper()
	dir := t.TempDir()

	bins := map[string]string{}
	for _, k := range []string{fieldCpu, workloadWakeup, modePeriodic, workloadChurn, workloadPingpong} {
		bins[k] = filepath.Join(dir, k)
	}

	return Request{
		Family:       modesLabel,
		Scenario:     "qos_nested",
		Mode:         tasksLabel,
		RunID:        "run",
		Node:         "node",
		Kernel:       "kernel",
		WorkDir:      dir,
		CPUs:         2,
		Rep:          1,
		ParentWeight: 300,
		Duration:     .001,
		Binaries:     bins,
	}
}

func TestBuildNestedAndQuota(t *testing.T) {
	r := request(t)

	p, err := Build(r)
	if err != nil {
		t.Fatal(err)
	}

	if p.Parents["qos-burstable-pod-a"] != "qos-burstable" || !p.Configs["qos-burstable"].Subtree ||
		len(p.Workloads) != 3 {
		t.Fatal(p)
	}

	r.Scenario = modeQuota

	p, err = Build(r)
	if err != nil || p.Configs["limited"].CPUMax != "50000 100000" {
		t.Fatal(p, err)
	}

	r.Scenario = "missing"
	if _, err = Build(r); err == nil {
		t.Fatal("unknown scenario")
	}
}

func TestSimulationCoversCatalog(t *testing.T) {
	for _, family := range []string{modesLabel, deltaLabel} {
		t.Run(family, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			rows, err := Simulate(ctx, family)
			if err != nil {
				t.Fatal(err)
			}

			seen := map[string]bool{}

			for _, row := range rows {
				if row["synthetic"] != true || row["campaign_eligible"] != false {
					t.Fatal(row)
				}

				seen[row["scenario"].(string)] = true
			}

			want := scenarios.ModeScenarioNames()
			if family == deltaLabel {
				want = scenarios.DeltaScenarioNames()
			}

			for _, name := range want {
				if !seen[name] {
					t.Fatalf("missing %s", name)
				}
			}
		})
	}
}

func TestSimulationRequiresDeadline(t *testing.T) {
	if _, err := Simulate(context.Background(), modesLabel); err == nil {
		t.Fatal("unbounded simulation")
	}
}

func TestSelectedSimulationOrdering(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()

	sel := Selection{Family: modesLabel, Scenarios: []string{modeQuota}, Modes: []string{"up", "smp"}, Reps: 2, Seed: 42}

	rows, err := SimulateSelected(ctx, sel)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 8 {
		t.Fatalf("rows=%d", len(rows))
	}

	for _, r := range rows {
		if r["scenario"] != modeQuota || r["mode_order"] == "" {
			t.Fatal(r)
		}
	}

	sel.Scenarios = []string{modeQuota, modeQuota}
	if _, err = SimulateSelected(ctx, sel); err == nil {
		t.Fatal("duplicate scenario accepted")
	}

	sel = Selection{Family: deltaLabel, Scenarios: []string{"steal"}, Arm: "stock", Reps: 1}
	if _, err = SimulateSelected(ctx, sel); err == nil {
		t.Fatal("invalid steal arm accepted")
	}
}
