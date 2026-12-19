package host

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

func TestGuardedUnitLifecycleAndSharedDependency(t *testing.T) {
	owner := ownership.Identity{Installation: "lab", Network: "n", ClusterUID: "c", OwnerUID: "node", Generation: 1}
	actual := owner
	active, ready, allowStop := false, false, false
	writes, waits := 0, 0
	journal := ownership.Store{Path: filepath.Join(t.TempDir(), "journal")}
	unit := UnitAction{
		Kind:      K8netd,
		Key:       "unit-op",
		Expected:  owner,
		Journal:   journal,
		Systemctl: "/usr/bin/systemctl",
		Owner:     func(context.Context) (ownership.Identity, error) { return actual, nil },
		Read: func(context.Context) (ServiceState, error) {
			state := inactiveState
			if active {
				state = statusActive
			}

			return ServiceState{LoadState: "loaded", ActiveState: state}, nil
		},
		Ready: func(context.Context) (bool, error) { return ready, nil },
		Guard: func(_ context.Context, start bool) error {
			if !start && !allowStop {
				return errors.New("shared dependent")
			}

			return nil
		},
		Fence: func(context.Context) error { return nil },
		Run: func(_ context.Context, r execx.Request) (execx.Result, error) {
			writes++

			switch r.Args[1] {
			case "start":
				active = true
			case "stop":
				active = false
			default:
				t.Fatalf("unexpected command %v", r.Args)
			}

			return execx.Result{}, nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	driver := reconcile.Driver{
		Lock: func(context.Context) (func(), error) { return func() {}, nil },
		Observe: func(context.Context, reconcile.Goal) (reconcile.Observation, error) {
			records, _, err := journal.Read()
			if err != nil {
				return reconcile.Observation{}, err
			}

			if len(records) == 1 && records[0].State == ownership.Verified {
				return reconcile.Observation{Done: true}, nil
			}

			return reconcile.Observation{Selected: string(K8netd)}, nil
		},
		Actions: []reconcile.Action{unit.Action()},
		Wait: func(context.Context, time.Duration) error {
			waits++
			if waits == 2 {
				ready = true
			}

			return nil
		},
	}
	if err := driver.Run(ctx, reconcile.Up, "plan"); err != nil || writes != 1 || waits < 2 {
		t.Fatalf("err=%v writes=%d waits=%d", err, writes, waits)
	}

	if err := unit.Restore(ctx); err == nil {
		t.Fatal("shared dependent did not block stop")
	}

	_, dirty, err := journal.Read()
	if err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}

	allowStop = true

	if err := unit.Restore(ctx); err != nil {
		t.Fatal(err)
	}

	if active || writes != 2 {
		t.Fatalf("active=%v writes=%d", active, writes)
	}

	actual.Installation = "lab-2"

	before := writes
	if _, err := unit.step(ctx); err == nil || writes != before {
		t.Fatal("foreign owner allowed mutation")
	}
}
