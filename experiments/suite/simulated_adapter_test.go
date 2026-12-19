package suite

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"time"

	. "github.com/onsi/gomega"

	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/burst"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type simulatedAdapter struct {
	binding    binding.Binding
	driver     *reconcile.Driver
	state      *string
	profile    string
	designHash string
	cellID     string
	simulation placement.Simulation
}

func simulatedOwner() ownership.Identity {
	return ownership.Identity{
		Installation: "simulated",
		Network:      "simulated",
		ClusterUID:   "simulated-cluster",
		OwnerUID:     "simulated-owner",
		Generation:   1,
	}
}

func (a *simulatedAdapter) Simulated() bool { return true }
func (a *simulatedAdapter) ObservedBinding(context.Context) (binding.Binding, error) {
	return a.binding, nil
}

func (a *simulatedAdapter) Prepare(ctx context.Context, store ownership.Store) error {
	record := ownership.Record{
		Key:           a.cellID,
		Action:        "simulated-profile",
		Owner:         simulatedOwner(),
		Before:        json.RawMessage(`{"profile":"baseline"}`),
		Preconditions: json.RawMessage(`{"simulated":true}`),
	}
	if err := store.Begin(record); err != nil {
		return err
	}

	if err := a.driver.Run(ctx, reconcile.FixturePrepare, a.designHash); err != nil {
		return err
	}

	if err := store.Advance(a.cellID, ownership.Acknowledged, json.RawMessage(`{"simulated":true}`)); err != nil {
		return err
	}

	return store.Advance(a.cellID, ownership.Verified, json.RawMessage(`{"simulated":true}`))
}

func (a *simulatedAdapter) Profile(ctx context.Context) (string, error) {
	Eventually(func() string {
		if *a.state != baselineLabel && *a.state != policyLeastAllocated && *a.state != policyMostAllocated {
			StopTrying("invalid fake fixture state").Now()
		}

		return *a.state
	}).WithContext(ctx).WithTimeout(time.Second).Should(Equal(a.profile))

	return *a.state, nil
}

func (a *simulatedAdapter) OpenWatch(context.Context) (burst.Watch, error) {
	return simulatedWatch{simulation: a.simulation}, nil
}

func (a *simulatedAdapter) CreateOnce(context.Context) (map[string]string, error) {
	created := map[string]string{}
	maps.Copy(created, a.simulation.Creates)

	return created, nil
}
func (a *simulatedAdapter) Fence(context.Context) error { return nil }

func (a *simulatedAdapter) Inspect(
	_ context.Context,
	_ ownership.Record,
) (identity ownership.Identity, matches bool, evidence json.RawMessage, resultErr error) {
	return simulatedOwner(), *a.state == baselineLabel, json.RawMessage(`{"profile":"baseline"}`), nil
}

func (a *simulatedAdapter) Restore(ctx context.Context, _ ownership.Record, _ string) error {
	if os.Getenv("K8LABS_SIM_TEST_FAIL_CLEANUP") == "1" {
		return errors.New("injected simulated cleanup failure")
	}

	return a.driver.Run(ctx, reconcile.FixtureRestore, a.designHash)
}

type simulatedWatch struct{ simulation placement.Simulation }

func (w simulatedWatch) Observe(_ context.Context, _ map[string]string) ([]placement.Observation, bool, error) {
	events := make([]placement.Observation, 11)
	for i := range events {
		events[i] = placement.Observation{At: time.Duration(i) * time.Second, Pods: w.simulation.Pods}
	}

	return events, w.simulation.CapacityExhausted, nil
}
func (w simulatedWatch) Close() error { return nil }
