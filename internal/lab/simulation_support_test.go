package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// Simulation contains in-memory facts only. It cannot attach to or mutate a lab.
type Simulation struct {
	Observation Observation
	Writes      int
	Applied     bool
}

// RunSimulation evaluates policy under the same ordered lease and guarded
// reconciler graph as other local operations, with a durable fake-effect journal.
func RunSimulation(ctx context.Context, dir string, goal Goal, want ownership.Identity, sim *Simulation) error {
	if sim == nil {
		return fmt.Errorf("missing simulation")
	}

	if err := os.MkdirAll(filepath.Join(dir, "locks"), 0o700); err != nil {
		return err
	}

	selected := ""
	driver := reconcile.Driver{Lock: func(ctx context.Context) (func(), error) {
		return ownership.Acquire(
			ctx,
			filepath.Join(dir, "locks"),
			[]ownership.Scope{{Level: ownership.Host, Name: "host"}, {Level: ownership.Cluster, Name: want.ClusterUID}},
		)
	}, Observe: func(_ context.Context, _ reconcile.Goal) (reconcile.Observation, error) {
		if sim.Applied {
			return reconcile.Observation{Done: true}, nil
		}

		d, err := Decide(goal, want, sim.Observation)
		if err != nil {
			return reconcile.Observation{}, err
		}

		switch d {
		case Noop, Observe:
			return reconcile.Observation{Done: true}, nil
		case Incomplete:
			return reconcile.Observation{}, fmt.Errorf("recovery is incomplete")
		default:
			selected = string(d)
			return reconcile.Observation{Selected: selected}, nil
		}
	}}

	for _, id := range []string{string(Create), string(Publish), string(Recover)} {
		actionID := id
		driver.Actions = append(
			driver.Actions,
			reconcile.Action{ID: actionID, Run: func(ctx context.Context, _ *reconcile.LabOperation) (reconcile.Result, error) {
				effect := reconcile.OwnedEffect{
					Journal: ownership.Store{Path: filepath.Join(dir, "journal.json")},
					Record: ownership.Record{
						Key:           "simulated-" + actionID,
						Action:        actionID,
						Owner:         want,
						Before:        json.RawMessage(`{"applied":false}`),
						Preconditions: json.RawMessage(`{"simulated":true}`),
					},
					Inspect: func(context.Context) (ownership.Identity, bool, json.RawMessage, error) {
						return sim.Observation.Owner, sim.Applied, json.RawMessage(`{"simulated":true}`), nil
					},
					Apply: func(context.Context, string) (json.RawMessage, error) {
						sim.Writes++
						sim.Applied = true

						return json.RawMessage(`{"simulated":true}`), nil
					},
				}

				done, err := effect.Step(ctx)
				if err != nil {
					return reconcile.Result{}, err
				}

				if !done {
					done, err = effect.Step(ctx)
					if err != nil {
						return reconcile.Result{}, err
					}

					if !done {
						return reconcile.Result{}, fmt.Errorf("fake postcondition not verified")
					}
				}

				return reconcile.Result{}, nil
			}},
		)
	}

	var g reconcile.Goal

	switch goal {
	case Up:
		g = reconcile.Up
	case Down:
		g = reconcile.Down
	case Restore:
		g = reconcile.Restore
	case Inspect:
		return fmt.Errorf("inspect has no reconciliation graph")
	default:
		return fmt.Errorf("unknown goal")
	}

	return driver.Run(ctx, g, "simulated-plan")
}
