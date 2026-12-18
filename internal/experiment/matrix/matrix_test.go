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
	for _, k := range []string{"cpu", "wakeup", "periodic", "churn", "pingpong"} {
		bins[k] = filepath.Join(dir, k)
	}
	return Request{Family: "modes", Scenario: "qos_nested", Mode: "tasks", RunID: "run", Node: "node", Kernel: "kernel", WorkDir: dir, CPUs: 2, Rep: 1, ParentWeight: 300, Duration: .001, Binaries: bins}
}
func TestBuildNestedAndQuota(t *testing.T) {
	r := request(t)
	p, err := Build(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.Parents["qos-burstable-pod-a"] != "qos-burstable" || !p.Configs["qos-burstable"].Subtree || len(p.Workloads) != 3 {
		t.Fatal(p)
	}
	r.Scenario = "quota"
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
	for _, family := range []string{"modes", "delta"} {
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
			if family == "delta" {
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
	if _, err := Simulate(context.Background(), "modes"); err == nil {
		t.Fatal("unbounded simulation")
	}
}
