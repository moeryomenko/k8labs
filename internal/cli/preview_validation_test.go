package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/moeryomenko/k8labs/experiments/catalog"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

func TestLabCommandsRegisteredOnRoot(t *testing.T) {
	root := New(io.Discard, io.Discard)
	for _, path := range [][]string{{commandCluster, "up"}, {commandCluster, "down"}, {commandCluster, "shutdown"}, {commandCluster, "kubeconfig"}, {commandSnapshot, "restore"}, {commandSnapshot, "delete"}, {commandSnapshot, pruneCommand}, {commandImage, "build"}} {
		cmd, remaining, err := root.Find(path)
		if err != nil || len(remaining) != 0 || cmd.Name() != path[len(path)-1] || cmd.RunE == nil {
			t.Fatalf("route %v missing: %v", path, err)
		}
	}
}

func TestValidateEveryRegisteredPlan(t *testing.T) {
	ids := catalog.Cases()
	if len(ids) != 18 {
		t.Fatalf("got %d cases, want 18", len(ids))
	}

	lock, err := readLock()
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			phase := "preview"
			if id == capacityCaseID {
				phase = modeSmoke
			}

			var (
				data []byte
				err  error
			)

			if id == phase8CaseID {
				p, e := phase8.Compile(
					[]phase8.Factor{{Name: "threads", Levels: []int{1, 2}}},
					phase8.Config{Repetitions: 2, Seed: 17, BudgetCap: 8, SecondsPerTrial: 600, CPUMillicoresPerTrial: 500},
				)
				if e != nil {
					t.Fatal(e)
				}

				data, err = json.Marshal(p)
			} else {
				data, err = plan.Compile(id, phase, 17, lock)
			}

			if err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(t.TempDir(), "design.json")
			if err = os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			gotID, gotPhase, err := validateAnyPlan(path)
			if err != nil || gotID != id || gotPhase != phase {
				t.Fatalf("validation: %s %s %v", gotID, gotPhase, err)
			}

			var object map[string]any
			if err = json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}

			object["unexpected"] = true

			data, err = json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}

			if err = os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			if _, _, err = validateAnyPlan(path); err == nil {
				t.Fatal("altered design accepted")
			}
		})
	}
}
