package lab

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestSimulationConvergesAndJournals(t *testing.T) {
	id := identity()
	sim := &Simulation{Observation: Observation{Known: true, Owner: id, Absent: true}}
	dir := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := RunSimulation(ctx, dir, Up, id, sim); err != nil {
		t.Fatal(err)
	}

	if sim.Writes != 1 || !sim.Applied {
		t.Fatalf("%+v", sim)
	}

	records, dirty, err := (ownership.Store{Path: filepath.Join(dir, "journal.json")}).Read()
	if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Verified {
		t.Fatalf("%+v %v %v", records, dirty, err)
	}
}

func TestSimulationNoWritesForBlockedAndHealthy(t *testing.T) {
	id := identity()
	for _, tc := range []struct {
		name string
		goal Goal
		obs  Observation
		fail bool
	}{{statusHealthy, Up, Observation{Known: true, Owner: id, Healthy: true}, false}, {"missing snapshot", Up, Observation{Known: true, Owner: id, Absent: true, NamedSnapshot: statusMissing}, true}, {"missing disk", Down, Observation{Known: true, Owner: id, ExpectedDisks: []Disk{{ID: diskLabel, Owner: id}}}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			sim := &Simulation{Observation: tc.obs}

			err := RunSimulation(ctx, dir, tc.goal, id, sim)
			if (err != nil) != tc.fail || sim.Writes != 0 {
				t.Fatalf("%v %+v", err, sim)
			}

			if _, err = os.Stat(filepath.Join(dir, "journal.json")); !os.IsNotExist(err) {
				t.Fatalf("unexpected journal: %v", err)
			}
		})
	}
}
